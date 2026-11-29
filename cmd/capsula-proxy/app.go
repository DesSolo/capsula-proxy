package main

import (
	"errors"
	"fmt"
	"log"
	"reflect"
	"sync"
	"time"

	"capsula-proxy/internal/admin"
	"capsula-proxy/internal/config"
	"capsula-proxy/internal/intercept"
	"capsula-proxy/internal/intercept/phrase"
	"capsula-proxy/internal/lapi"
	"capsula-proxy/internal/llm"
	"capsula-proxy/internal/proxy"
	"capsula-proxy/internal/radio"
	"capsula-proxy/internal/upstream"
)

// app — живое состояние прокси: текущий конфиг, цепочка перехватчиков,
// статус lapi. Реализует admin.Controller.
type app struct {
	path    string
	started time.Time
	boot    *config.Config // с ним стартовали: листенер, CA, апстрим, lapi, admin
	store   *phrase.StreamStore
	journal *phrase.Journal // последние фразы для админки, переживает reload
	radio   *radio.Station  // nil — музыка выключена на старте
	chain   *intercept.Live
	srv     *proxy.Server
	dialer  *upstream.Dialer

	mu        sync.Mutex
	cfg       *config.Config // последний применённый
	loadedAt  time.Time
	reloads   int
	reloadErr string
	lapi      lapiState
}

type lapiState struct {
	State string    `json:"state"` // disabled | pending | on | error
	Error string    `json:"error,omitempty"`
	At    time.Time `json:"at,omitzero"`
}

func (a *app) setLapi(err error) {
	st := lapiState{State: "on", At: time.Now()}
	if err != nil {
		st.State, st.Error = "error", err.Error()
	}
	a.mu.Lock()
	a.lapi = st
	a.mu.Unlock()
}

// buildChain собирает перехватчики из reload-абельной части конфига
// (rules, music, debug). StreamStore и Station общие, чтобы не терять в полёте
// stream_id и играющий поток.
func buildChain(cfg *config.Config, store *phrase.StreamStore, st *radio.Station, j *phrase.Journal) (intercept.Chain, error) {
	audio, err := loadSayAudio(cfg.Rules)
	if err != nil {
		return nil, fmt.Errorf("say_file: %w", err)
	}
	// Порядок важен: Rules (точные match) раньше Music (префиксный «включи X»),
	// чтобы конкретные правила не перехватывались общим музыкальным хендлером.
	handlers := []phrase.Handler{phrase.NewRules(cfg.Rules)}
	if cfg.Music.Enabled {
		resolver := buildMusicResolver(cfg.Music)
		m := phrase.NewMusic(resolver, cfg.Music.Prefixes, nil)
		if st != nil { // nil, если музыку включили reload'ом: поток только после рестарта
			m.Radio = st
			// управление потоком раньше Music: «включи следующий трек» иначе ушло бы в поиск.
			rp := cfg.Music.Radio
			handlers = append(handlers, phrase.NewRadioControl(st, resolver, phrase.RadioPhrases{
				Skip: rp.SkipPhrases, Replay: rp.ReplayPhrases, Back: rp.BackPhrases, Like: rp.LikePhrases,
			}))
		}
		handlers = append(handlers, m)
		log.Printf("music: включён (%d статич. трек(ов), мтс=%v, префиксы %v)",
			len(cfg.Music.Tracks), cfg.Music.MTS.Token != "", prefixesOrDefault(cfg.Music.Prefixes))
	}
	if h := buildLLM(cfg); h != nil {
		handlers = append(handlers, h)
	}
	handlers = append(handlers, phrase.NewAudioSay(audio, store))

	phrases := phrase.New(handlers...)
	phrases.Debug = cfg.Debug
	phrases.Journal = j
	return intercept.Chain{phrases}, nil
}

// buildLLM: ответ говорится через lapi, без него хендлер не нужен.
func buildLLM(cfg *config.Config) phrase.Handler {
	c := cfg.LLM
	if !c.Enabled {
		return nil
	}
	if !cfg.Lapi.Enabled || c.APIKey == "" {
		log.Printf("llm: выключен: нужны lapi.enabled и llm.api_key")
		return nil
	}
	cl := llm.New(c.APIKey)
	if c.BaseURL != "" {
		cl.BaseURL = c.BaseURL
	}
	if c.Model != "" {
		cl.Model = c.Model
	}
	cl.System, cl.MaxTokens, cl.Effort, cl.Extra = c.System, c.MaxTokens, c.ReasoningEffort, c.Extra
	h := phrase.NewLLM(cl, lapi.NewClient(""), c.Prefixes, c.MaxChars)
	h.Turns = max(c.HistoryTurns, 0)
	h.Idle = time.Duration(c.HistoryIdleMin) * time.Minute
	h.Dialog, h.StopPhrases = c.Dialog, c.StopPhrases
	h.DialogWindow = time.Duration(c.DialogWindowSec) * time.Second
	log.Printf("llm: включён (%s, модель %s, префиксы %v, история %d обм./%v, диалог=%v)",
		cl.BaseURL, cl.Model, h.Prefixes, h.Turns, h.Idle, h.Dialog)
	return h
}

func (a *app) Reload() (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	cfg, err := config.Load(a.path)
	if err == nil {
		var ch intercept.Chain
		if ch, err = buildChain(cfg, a.store, a.radio, a.journal); err == nil {
			a.chain.Store(ch)
			a.srv.Debug.Store(cfg.Debug)
			a.cfg, a.loadedAt, a.reloadErr = cfg, time.Now(), ""
			a.reloads++
		}
	}
	if err != nil {
		a.reloadErr = err.Error()
		log.Printf("reload: %v (работает прежний конфиг)", err)
		return nil, err
	}
	restart := restartRequired(a.boot, cfg)
	log.Printf("reload: ок, %d rule(s); нужен рестарт для: %v", len(cfg.Rules), restart)
	return map[string]any{
		"ok":               true,
		"config":           summarize(cfg),
		"restart_required": restart,
	}, nil
}

// Like лайкает слышимый трек потока напрямую в МТС (admin.Liker).
func (a *app) Like() (string, error) {
	if a.radio == nil {
		return "", admin.ErrNothingPlaying
	}
	t, ok := a.radio.Playing()
	if !ok {
		return "", admin.ErrNothingPlaying
	}
	if t.ID == "" {
		return t.Title, errors.New("у трека нет id в МТС — лайкнуть нельзя")
	}
	a.mu.Lock()
	m := a.cfg.Music
	a.mu.Unlock()
	if err := buildMusicResolver(m).Like(t.ID); err != nil {
		return t.Title, err
	}
	log.Printf(">>> radio: лайк из админки %q", t.Title)
	return t.Title, nil
}

func (a *app) Status() any {
	a.mu.Lock()
	defer a.mu.Unlock()
	var radioStatus any
	if a.radio != nil {
		radioStatus = a.radio.Status()
	}
	return map[string]any{
		"radio":      radioStatus,
		"started_at": a.started,
		"uptime":     time.Since(a.started).Round(time.Second).String(),
		"config": map[string]any{
			"path":              a.path,
			"loaded_at":         a.loadedAt,
			"reloads":           a.reloads,
			"last_reload_error": a.reloadErr,
			"restart_required":  restartRequired(a.boot, a.cfg),
		},
		"phrases": summarize(a.cfg),
		"recent":  a.journal.Recent(),
		"lapi":    a.lapi,
		"upstream": map[string]any{
			"ips":     a.dialer.IPs(),
			"resolve": a.dialer.LastResolve(),
			"last":    a.dialer.Last(),
		},
	}
}

func summarize(cfg *config.Config) map[string]any {
	rules := make([]map[string]string, 0, len(cfg.Rules))
	for _, r := range cfg.Rules {
		rules = append(rules, map[string]string{"match": r.Match, "action": ruleAction(r)})
	}
	llmModel := ""
	if cfg.LLM.Model != "" {
		llmModel = cfg.LLM.Model
	} else if cfg.LLM.Enabled {
		llmModel = llm.New("").Model
	}
	return map[string]any{
		"rules":      len(cfg.Rules),
		"rules_list": rules,
		"music": map[string]any{
			"enabled":  cfg.Music.Enabled,
			"prefixes": prefixesOrDefault(cfg.Music.Prefixes),
			"tracks":   len(cfg.Music.Tracks),
			"mts":      cfg.Music.MTS.Token != "", // сам токен не отдаём
		},
		"llm":          cfg.LLM.Enabled && cfg.LLM.APIKey != "" && cfg.Lapi.Enabled, // ключ не отдаём
		"llm_model":    llmModel,
		"llm_prefixes": phrase.NewLLM(nil, nil, cfg.LLM.Prefixes, 0).Prefixes,
		"debug":        cfg.Debug,
	}
}

// ruleAction — что делает правило, коротко для админки.
func ruleAction(r config.Rule) string {
	switch {
	case r.SayFile != "":
		return "голос из файла " + r.SayFile
	case r.Say != "":
		return "скажет «" + r.Say + "»"
	case r.Title != "":
		return "включит «" + r.Title + "»"
	case r.URL != "":
		return "включит " + r.URL
	}
	return "—"
}

// restartRequired — поля, изменённые в файле, но применяемые только на старте.
func restartRequired(boot, cur *config.Config) []string {
	out := []string{}
	diff := func(name string, a, b any) {
		if !reflect.DeepEqual(a, b) {
			out = append(out, name)
		}
	}
	diff("listen", boot.Listen, cur.Listen)
	diff("sni", boot.SNI, cur.SNI)
	diff("ca", [2]string{boot.CACert, boot.CAKey}, [2]string{cur.CACert, cur.CAKey})
	diff("upstream_dns", [2]any{boot.UpstreamDNS, boot.UpstreamRefreshSec}, [2]any{cur.UpstreamDNS, cur.UpstreamRefreshSec})
	diff("lapi", boot.Lapi, cur.Lapi)
	diff("admin", boot.Admin, cur.Admin)
	// Сервер потока поднимается на старте: сменить его параметры — рестарт.
	br, cr := boot.Music.Radio, cur.Music.Radio
	diff("music.radio", [4]any{br.Listen, br.BufferMB, br.LeadSec, br.FeedbackOn()},
		[4]any{cr.Listen, cr.BufferMB, cr.LeadSec, cr.FeedbackOn()})
	if !boot.Music.Enabled && cur.Music.Enabled {
		out = append(out, "music.enabled") // сервер потока поднимается на старте
	}
	diff("log_file", [2]any{boot.LogFile, boot.LogMaxMB}, [2]any{cur.LogFile, cur.LogMaxMB})
	return out
}
