// Package admin — HTTP-управление прокси: GET / (страница из web/), GET /status, POST /reload.
package admin

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"capsula-proxy/internal/lapi"
	"capsula-proxy/internal/ring"
)

// Controller — то, чем управляет админка.
type Controller interface {
	Status() any
	// Reload перечитывает конфиг. При ошибке работает прежняя конфигурация.
	Reload() (any, error)
}

// Liker — лайк слышимому треку в бэкенде музыки, без колонки. Если Controller
// его реализует, регистрируется POST /like.
type Liker interface {
	// Like возвращает название лайкнутого трека.
	Like() (title string, err error)
}

// ErrNothingPlaying — поток не играет, лайкать нечего.
var ErrNothingPlaying = errors.New("сейчас ничего не играет")

// Speaker — ручки lapi колонки. Подключается, если lapi включён; иначе nil.
type Speaker interface {
	Say(text string) error    // произнести дословно
	Phrase(text string) error // вбросить как команду
	SetVolume(n int) error
	GetVolume() (lapi.Volume, error)
	WatchVolume(ctx context.Context, fn func(lapi.Volume)) error
}

// Ring — LED-кольцо с эффектами (ring.Animator). nil — ручки /rgb не регистрируются.
type Ring interface {
	Set(ring.State) (ring.State, error)
	State() ring.State
	Active() string // что горит сейчас: эффект кольца или светомузыка
	Last() []string
	Subscribe() (<-chan []string, func())
}

//go:embed web
var embedded embed.FS

// Web — статика страницы: каталог с диска, если он есть, иначе вшитая в бинарь.
// С диска файлы читаются на каждый запрос, страницу можно править без пересборки.
func Web(dir string) (fs.FS, error) {
	if dir != "" {
		st, err := os.Stat(dir)
		if err == nil && st.IsDir() {
			return os.DirFS(dir), nil
		}
		if err == nil {
			err = fmt.Errorf("%s не каталог", dir)
		}
		return webEmbedded(), err
	}
	return webEmbedded(), nil
}

func webEmbedded() fs.FS {
	sub, err := fs.Sub(embedded, "web")
	if err != nil {
		panic(err)
	}
	return sub
}

// Handler отдаёт ручки админки под Basic auth. Пустой password — без авторизации.
// spk == nil — ручки колонки (/say, /volume) не регистрируются, rg == nil — /rgb.
// web — статика страницы (см. Web), nil — вшитая.
func Handler(c Controller, spk Speaker, rg Ring, web fs.FS, user, password string) http.Handler {
	if web == nil {
		web = webEmbedded()
	}
	mux := http.NewServeMux()
	static := http.FileServerFS(web)
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		static.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, c.Status())
	})
	mux.HandleFunc("POST /reload", func(w http.ResponseWriter, _ *http.Request) {
		res, err := c.Reload()
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	if l, ok := c.(Liker); ok {
		mux.HandleFunc("POST /like", func(w http.ResponseWriter, _ *http.Request) {
			title, err := l.Like()
			switch {
			case errors.Is(err, ErrNothingPlaying):
				writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
			case err != nil:
				writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error(), "title": title})
			default:
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "title": title})
			}
		})
	}
	if spk != nil {
		registerSpeaker(mux, spk)
	}
	if rg != nil {
		registerRing(mux, rg)
	}
	if password == "" {
		return mux
	}
	if user == "" {
		user = "admin"
	}
	return basicAuth(mux, user, password)
}

// registerSpeaker навешивает ручки колонки на базе lapi.
func registerSpeaker(mux *http.ServeMux, spk Speaker) {
	// POST /say {text, raw?}: по умолчанию произносит дословно («повтори за мной»);
	// raw=true — вбрасывает текст как команду (штатный флоу бэкенда).
	mux.HandleFunc("POST /say", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text string `json:"text"`
			Raw  bool   `json:"raw"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Text == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "text пуст"})
			return
		}
		var err error
		if in.Raw {
			err = spk.Phrase(in.Text)
		} else {
			err = spk.Say(in.Text)
		}
		speakerResult(w, err)
	})
	// GET /volume -> {value, percent}: текущая громкость, в т.ч. выставленная голосом.
	mux.HandleFunc("GET /volume", func(w http.ResponseWriter, _ *http.Request) {
		v, err := spk.GetVolume()
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, v)
	})
	// POST /volume {value}
	mux.HandleFunc("POST /volume", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Value int `json:"value"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Value < 0 || in.Value > 100 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "value вне 0..100"})
			return
		}
		speakerResult(w, spk.SetVolume(in.Value))
	})
	// GET /volume/stream — SSE: текущая громкость, затем каждое изменение
	// (голосом, кнопками, из админки). Умер pactl — поток закрывается, браузер переподключится.
	mux.HandleFunc("GET /volume/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		rc := http.NewResponseController(w)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		vols := make(chan lapi.Volume, 1)
		done := make(chan error, 1)
		go func() {
			done <- spk.WatchVolume(ctx, func(v lapi.Volume) {
				select { // нужна только последняя
				case <-vols:
				default:
				}
				vols <- v
			})
		}()
		ping := time.NewTicker(20 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case err := <-done:
				fmt.Fprintf(w, "event: fail\ndata: %s\n\n", strings.ReplaceAll(err.Error(), "\n", " "))
				rc.Flush()
				return
			case v := <-vols:
				b, _ := json.Marshal(v)
				if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil || rc.Flush() != nil {
					return
				}
			case <-ping.C:
				if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil || rc.Flush() != nil {
					return
				}
			}
		}
	})
}

// registerRing навешивает ручки LED-кольца.
func registerRing(mux *http.ServeMux, rg Ring) {
	mux.HandleFunc("GET /rgb", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"state": rg.State(), "active": rg.Active(),
			"effects": ring.Effects, "music_effects": ring.MusicEffects, "music_modes": ring.MusicModes, "fps": ring.FPS})
	})
	// POST /rgb {effect, colors, speed, brightness, top, music_on, music,
	// music_colors, delay_ms}: поля
	// накладываются на текущее состояние, чего нет в запросе — остаётся.
	mux.HandleFunc("POST /rgb", func(w http.ResponseWriter, r *http.Request) {
		in := rg.State()
		if !decode(w, r, &in) {
			return
		}
		st, err := rg.Set(in)
		switch {
		case errors.Is(err, ring.ErrInvalid):
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		case err != nil:
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error(), "state": st})
		default:
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": st, "active": rg.Active()})
		}
	})
	// GET /rgb/stream — SSE: кадры, которые уходят на кольцо (data: rrggbb,rrggbb,...).
	mux.HandleFunc("GET /rgb/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		rc := http.NewResponseController(w)
		frames, cancel := rg.Subscribe()
		defer cancel()
		send := func(f []string) bool {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", strings.Join(f, ",")); err != nil {
				return false
			}
			return rc.Flush() == nil
		}
		if f := rg.Last(); f != nil && !send(f) {
			return
		}
		ping := time.NewTicker(20 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case f := <-frames:
				if !send(f) {
					return
				}
			case <-ping.C:
				if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil || rc.Flush() != nil {
					return
				}
			}
		}
	})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json: " + err.Error()})
		return false
	}
	return true
}

// speakerResult: ошибка lapi -> 502 (колонка/патч недоступны), иначе ok.
func speakerResult(w http.ResponseWriter, err error) {
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// CheckListen запрещает слушать не-loopback без пароля.
func CheckListen(listen, password string) error {
	if password != "" {
		return nil
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("admin.listen %q: %w", listen, err)
	}
	if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
		return nil
	}
	return errors.New("admin.listen не на loopback — задай admin.password")
}

func basicAuth(next http.Handler, user, password string) http.Handler {
	// Сравниваем хэши: ConstantTimeCompare не скрывает разницу в длине.
	wantU, wantP := sha256.Sum256([]byte(user)), sha256.Sum256([]byte(password))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		gotU, gotP := sha256.Sum256([]byte(u)), sha256.Sum256([]byte(p))
		okU := subtle.ConstantTimeCompare(gotU[:], wantU[:])
		okP := subtle.ConstantTimeCompare(gotP[:], wantP[:])
		if okU&okP != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="capsula-proxy", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}
