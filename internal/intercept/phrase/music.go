package phrase

import (
	"errors"
	"log"
	"strings"

	"capsula-proxy/internal/music"
)

// Music ловит музыкальные фразы: если asr начинается с одного из Prefixes
// («включи», «поставь», «запусти»), остаток разбирается music.ParseRequest
// (трек / «альбом X» / «мою волну» / «избранное») и резолвится в прямые URL. Трек
// играет одной media-командой; альбом, волна и избранное — радиопотоком Radio (internal/radio),
// который сам докачивает продолжение. Не нашли — пропускаем дальше, штатный
// ответ колонки не трогаем. Поиск трека — только если бэкенд сам счёл фразу
// запросом музыки (MusicAsked), иначе «поставь будильник» ушло бы в поиск.
// Волна, избранное и альбом узнаются по своим словам: «включи мою волну»
// бэкенд понимает как radio.play.
type Music struct {
	Resolver music.Resolver
	Prefixes []string
	Radio    Radio // nil — от альбома и волны играет только первая порция
}

// Radio — бесконечный поток (internal/radio.Station).
type Radio interface {
	Play(r music.Resolver, page music.Page, title string) (url string)
	Stop()
}

// NewMusic. Если prefixes пуст — берутся дефолтные глаголы запуска.
func NewMusic(r music.Resolver, prefixes []string, radio Radio) *Music {
	if len(prefixes) == 0 {
		prefixes = []string{"включи", "поставь", "запусти"}
	}
	return &Music{Resolver: r, Prefixes: prefixes, Radio: radio}
}

func (*Music) Name() string { return "music" }

func (h *Music) Handle(p *Phrase) ([]any, bool) {
	if h.Resolver == nil {
		return nil, false
	}
	query, ok := h.query(p.ASR)
	if !ok || query == "" {
		return nil, false
	}
	req := music.ParseRequest(query)
	if req.Kind == music.KindTrack && !p.MusicAsked() {
		log.Printf("[music] %q: бэкенд не считает это музыкой (%s), не трогаю", p.ASR, p.Intent())
		return nil, false
	}
	page, err := h.Resolver.Resolve(req)
	if err != nil {
		if !errors.Is(err, music.ErrNoMatch) {
			log.Printf("[music] %s %q: resolve: %v", req.Kind, req.Text, err)
		}
		return nil, false
	}
	if req.Kind != music.KindTrack && h.Radio != nil {
		title := streamTitle(req)
		url := h.Radio.Play(h.Resolver, page, title)
		log.Printf(">>> music %s %q phrase_id=%s -> поток %s", req.Kind, req.Text, p.ID, url)
		return []any{MediaCommand(url, title, p.ID, false)}, true
	}
	if h.Radio != nil {
		h.Radio.Stop()
	}
	log.Printf(">>> music %s %q phrase_id=%s -> %d трек(ов), первый %s",
		req.Kind, req.Text, p.ID, len(page.Tracks), page.Tracks[0].URL)
	return QueueCommands(page.Tracks, p.ID), true
}

func streamTitle(req music.Request) string {
	switch req.Kind {
	case music.KindWave:
		return "Моя волна"
	case music.KindLikes:
		return "Мне нравится"
	}
	return req.Text
}

// QueueCommands — media-команды: первая заменяет текущий плейлист, остальные
// дописываются.
func QueueCommands(tracks []music.Track, phraseID string) []any {
	cmds := make([]any, 0, len(tracks))
	for i, t := range tracks {
		cmds = append(cmds, MediaCommand(t.URL, t.Title, phraseID, i > 0))
	}
	return cmds
}

// normalize — нижний регистр, без пунктуации и лишних пробелов (как asr бэкенда).
func normalize(s string) string {
	s = strings.ReplaceAll(strings.ToLower(s), "ё", "е")
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(".,!?;:«»\"'", r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// query снимает с asr первый подходящий префикс и возвращает остаток-запрос.
func (h *Music) query(asr string) (string, bool) {
	low := strings.ToLower(strings.TrimSpace(asr))
	for _, pre := range h.Prefixes {
		pre = strings.ToLower(strings.TrimSpace(pre))
		if pre == "" {
			continue
		}
		if low == pre {
			return "", true // «включи» без запроса — наш префикс, но пусто
		}
		if rest, found := strings.CutPrefix(low, pre+" "); found {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}
