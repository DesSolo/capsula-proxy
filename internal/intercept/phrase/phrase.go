// Package phrase перехватывает ответы /phrase/result и /phrase/create
// и даёт Handler'ам подменить команды для распознанной фразы.
//
// Новая логика (МТС/Яндекс и т.п.) — это новый Handler, HTTP/JSON трогать не нужно.
package phrase

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"capsula-proxy/internal/intercept"
)

// Phrase — распознанная фраза: result.phrase_result (старый формат) или result.
type Phrase struct {
	ASR string // asr_text
	ID  string // phrase_id
	Raw map[string]any
}

// Commands — исходные команды бэкенда для этой фразы.
func (p *Phrase) Commands() []any {
	c, _ := p.Raw["commands"].([]any)
	return c
}

// TTSStreamIDs — stream_id из всех tts-команд ответа (аудио качается с /stream).
func (p *Phrase) TTSStreamIDs() []string {
	var out []string
	for _, c := range p.Commands() {
		m, ok := c.(map[string]any)
		if !ok || m["type"] != "tts" {
			continue
		}
		if sid, _ := m["stream_id"].(string); sid != "" {
			out = append(out, sid)
		}
	}
	return out
}

// Intent — как бэкенд понял фразу: music.play_track, controls.next, radio.play…
func (p *Phrase) Intent() string {
	s, _ := p.Raw["intent"].(string)
	return s
}

// MusicAsked — бэкенд распознал запрос музыки: intent music.play* (play, play_track,
// play_artist). Запасной признак — подсказка subscription_required_hint, которую он
// шлёт без подписки VK Музыки. skill "music" не годится: у music.previous он тот же.
// Будильники, таймеры, радио и прочее идут с другими интентами.
func (p *Phrase) MusicAsked() bool {
	if strings.HasPrefix(p.Intent(), "music.play") {
		return true
	}
	for _, c := range p.Commands() {
		if m, ok := c.(map[string]any); ok && m["type"] == "hint" && m["subscription_required_hint"] == true {
			return true
		}
	}
	return false
}

// Handler возвращает команды для колонки. ok=false — фраза не его, идём дальше.
type Handler interface {
	Name() string
	Handle(p *Phrase) (commands []any, ok bool)
}

// Interceptor реализует intercept.Interceptor. Срабатывает первый Handler с ok=true.
type Interceptor struct {
	Handlers []Handler
	Debug    bool
	Journal  *Journal // nil — фразы не запоминаются
}

func New(handlers ...Handler) *Interceptor {
	return &Interceptor{Handlers: handlers}
}

func (*Interceptor) Name() string { return "phrase" }

func (*Interceptor) Match(r *http.Request) bool {
	p := r.URL.Path
	return strings.Contains(p, "/phrase/result") || strings.Contains(p, "/phrase/create")
}

func (it *Interceptor) Intercept(ex *intercept.Exchange) error {
	var data map[string]any
	if err := json.Unmarshal(ex.Body, &data); err != nil {
		it.debugf("%s: not json (%v): %.300s", ex.Req.URL.Path, err, ex.Body)
		return nil
	}
	pr := findPhrase(data)
	if pr == nil {
		it.debugf("%s: no asr_text in result: %s", ex.Req.URL.Path, ex.Body)
		return nil
	}
	p := &Phrase{Raw: pr}
	p.ASR, _ = pr["asr_text"].(string)
	p.ID, _ = pr["phrase_id"].(string)
	if p.ID == "" {
		p.ID, _ = data["qid"].(string)
	}
	it.debugf("%s: asr=%q id=%s body=%s", ex.Req.URL.Path, p.ASR, p.ID, ex.Body)
	if p.ASR == "" {
		return nil
	}
	e := Entry{At: time.Now(), ASR: p.ASR}
	defer func() { it.Journal.add(e) }()
	for _, h := range it.Handlers {
		cmds, ok := h.Handle(p)
		if !ok {
			continue
		}
		e.Handler = h.Name()
		pr["commands"] = cmds
		nb, err := json.Marshal(data)
		if err != nil {
			return err
		}
		ex.Body = nb
		return nil
	}
	return nil
}

// findPhrase возвращает объект с asr_text и commands: в старом формате это
// result.phrase_result, в новом — сам result.
func findPhrase(data map[string]any) map[string]any {
	if pr := dig(data, "result", "phrase_result"); pr != nil {
		return pr
	}
	if r := dig(data, "result"); r != nil {
		if _, ok := r["asr_text"]; ok {
			return r
		}
	}
	return nil
}

func dig(m map[string]any, keys ...string) map[string]any {
	cur := m
	for _, k := range keys {
		nxt, ok := cur[k].(map[string]any)
		if !ok {
			return nil
		}
		cur = nxt
	}
	return cur
}

func (it *Interceptor) debugf(format string, args ...any) {
	if it.Debug {
		log.Printf("[phrase] "+format, args...)
	}
}
