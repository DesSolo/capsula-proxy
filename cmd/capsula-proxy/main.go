// capsula-proxy — локальный MITM на самой колонке Капсула.
//
// Колонка резолвит vc.go.mail.ru -> 127.0.0.1 (через /etc/hosts) и коннектится сюда.
// Голос (h2) сплайсится к бэкенду как есть, http/1.1 переписывается перехватчиками.
// Не для продакшена: серт апстрима не проверяем.
package main

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"capsula-proxy/internal/admin"
	"capsula-proxy/internal/certs"
	"capsula-proxy/internal/config"
	"capsula-proxy/internal/intercept"
	"capsula-proxy/internal/intercept/phrase"
	"capsula-proxy/internal/lapi"
	"capsula-proxy/internal/logfile"
	"capsula-proxy/internal/music"
	"capsula-proxy/internal/proxy"
	"capsula-proxy/internal/radio"
	"capsula-proxy/internal/ring"
	"capsula-proxy/internal/sound"
	"capsula-proxy/internal/upstream"
)

// soundDevice — monitor синка master: туда идёт музыка (громкость lapi крутит его же).
const soundDevice = "master.monitor"

func main() {
	path := "settings.yaml"
	if len(os.Args) > 1 {
		path = os.Args[1]
	}
	cfg, err := config.Load(path)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.LogFile != "" {
		w, err := logfile.Open(cfg.LogFile, int64(cfg.LogMaxMB)<<20)
		if err != nil {
			log.Printf("%v (лог только в stderr)", err)
		} else {
			log.SetOutput(io.MultiWriter(os.Stderr, w))
		}
	}
	ca, err := certs.LoadOrCreate(cfg.CACert, cfg.CAKey, cfg.SNI)
	if err != nil {
		log.Fatalf("ca: %v", err)
	}

	store := phrase.NewStreamStore()
	var station *radio.Station
	if cfg.Music.Enabled {
		station = radio.New(cfg.Music.Radio.Listen)
		station.BufferBytes = cfg.Music.Radio.BufferMB << 20
		station.Lead = time.Duration(cfg.Music.Radio.LeadSec) * time.Second
		station.NoFeedback = !cfg.Music.Radio.FeedbackOn()
		station.UA = cfg.Music.MTS.UA
		go serveRadio(station)
	}
	journal := phrase.NewJournal(30)
	chain, err := buildChain(cfg, store, station, journal)
	if err != nil {
		log.Fatal(err)
	}
	dialer := upstream.New(cfg.SNI, cfg.UpstreamDNS,
		time.Duration(cfg.UpstreamRefreshSec)*time.Second)
	go dialer.Run(context.Background())
	live := intercept.NewLive(chain)
	srv := &proxy.Server{
		SNI:      cfg.SNI,
		CA:       ca,
		Upstream: dialer,
		ModifyResponse: func(resp *http.Response) error {
			if store.ReplaceResponse(resp) {
				return nil
			}
			return live.ModifyResponse(resp)
		},
	}
	srv.Debug.Store(cfg.Debug)

	a := &app{
		path: path, started: time.Now(), boot: cfg, cfg: cfg, loadedAt: time.Now(),
		store: store, journal: journal, radio: station, chain: live, srv: srv, dialer: dialer,
		lapi: lapiState{State: "disabled"},
	}

	// Кольцо живёт на lapi; состояние переживает рестарт в ring.json рядом с конфигом.
	var rg *ring.Animator
	if cfg.Lapi.Enabled {
		client := lapi.NewClient("")
		rg = ring.New(func(frame []string) error {
			return client.SetRGB(ring.LAPIFrame(frame))
		})
		rg.Audio = sound.New(soundDevice)
		rg.StatePath = filepath.Join(filepath.Dir(path), "ring.json")
		rg.Readback = ring.SysfsReadback("/sys/class/leds", ring.HwLeds)
		if station != nil {
			rg.Playing = func() bool { _, ok := station.Playing(); return ok }
		}
	}

	// lapi патчится в памяти voice-agent и слетает на ребуте, поэтому включаем
	// на каждом старте. В фоне (может ждать появления процесса), чтобы не
	// задерживать листенер. Ошибка не фатальна — прокси работает и без lapi.
	if cfg.Lapi.Enabled {
		a.lapi = lapiState{State: "pending"}
		go func() {
			err := lapi.Enable(lapi.Options{
				Process:   cfg.Lapi.Process,
				ModeArg:   cfg.Lapi.ModeArg,
				OffsetHex: cfg.Lapi.OffsetHex,
				ExpectHex: cfg.Lapi.ExpectHex,
				PatchHex:  cfg.Lapi.PatchHex,
				WaitSec:   cfg.Lapi.WaitSec,
			})
			a.setLapi(err)
			if err != nil {
				log.Printf("lapi: не включён: %v", err)
				return
			}
			log.Printf("lapi: включён (memory-патч voice-agent)")
			if err := rg.Restore(); err != nil {
				log.Printf("ring: восстановить состояние: %v", err)
			}
		}()
	}

	if cfg.Admin.Listen != "" {
		// Ручки колонки (/say, /volume, /rgb) — только если lapi включён.
		var (
			spk admin.Speaker
			arg admin.Ring
		)
		if cfg.Lapi.Enabled {
			spk, arg = lapi.NewClient(""), rg
		}
		go serveAdmin(cfg.Admin, a, spk, arg)
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.Listen, err)
	}
	log.Printf("capsula-proxy listening on %s -> upstream %s (dns %v), %d rule(s)",
		cfg.Listen, cfg.SNI, cfg.UpstreamDNS, len(cfg.Rules))
	log.Fatal(srv.Serve(ln))
}

// serveAdmin не роняет прокси: голос важнее админки.
func serveAdmin(cfg config.Admin, a *app, spk admin.Speaker, rg admin.Ring) {
	if err := admin.CheckListen(cfg.Listen, cfg.Password); err != nil {
		log.Printf("admin: не запущен: %v", err)
		return
	}
	web, err := admin.Web(cfg.WebDir)
	switch {
	case err != nil:
		log.Printf("admin: web_dir: %v, страница из бинаря", err)
	case cfg.WebDir != "":
		log.Printf("admin: страница из %s", cfg.WebDir)
	}
	s := &http.Server{
		Addr:              cfg.Listen,
		Handler:           admin.Handler(a, spk, rg, web, cfg.User, cfg.Password),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("admin: слушаю %s", cfg.Listen)
	log.Printf("admin: %v", s.ListenAndServe())
}

// serveRadio не роняет прокси: без потока волна просто не заиграет.
func serveRadio(st *radio.Station) {
	s := &http.Server{Addr: st.Addr, Handler: st, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("radio: слушаю %s", st.Addr)
	log.Printf("radio: %v", s.ListenAndServe())
}

// buildMusicResolver: статические треки из конфига, затем МТС Музыка (если
// задан токен).
func buildMusicResolver(cfg config.Music) music.Chain {
	entries := make([]music.StaticEntry, 0, len(cfg.Tracks))
	for _, t := range cfg.Tracks {
		entries = append(entries, music.StaticEntry{
			Query: t.Query,
			Track: music.Track{URL: t.URL, Title: t.Title},
		})
	}
	chain := music.Chain{music.NewStatic(entries)}
	if cfg.MTS.Token != "" {
		m := music.NewMTS(cfg.MTS.Token)
		if cfg.MTS.BaseURL != "" {
			m.BaseURL = cfg.MTS.BaseURL
		}
		if cfg.MTS.Quality != "" {
			m.Quality = cfg.MTS.Quality
		}
		if cfg.MTS.Codecs != "" {
			m.Codecs = cfg.MTS.Codecs
		}
		if cfg.MTS.UA != "" {
			m.UA = cfg.MTS.UA
		}
		if cfg.MTS.QueueSize > 0 {
			m.Limit = cfg.MTS.QueueSize
		}
		chain = append(chain, m)
	}
	return chain
}

func prefixesOrDefault(p []string) []string {
	if len(p) == 0 {
		return []string{"включи", "поставь", "запусти"}
	}
	return p
}

// loadSayAudio читает Ogg/Opus для каждого правила с say_file: match -> байты.
func loadSayAudio(rules []config.Rule) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, r := range rules {
		if r.SayFile == "" {
			continue
		}
		b, err := os.ReadFile(r.SayFile)
		if err != nil {
			return nil, err
		}
		out[r.Match] = b
		log.Printf("say_file %q <- %s (%d B)", r.Match, r.SayFile, len(b))
	}
	return out, nil
}
