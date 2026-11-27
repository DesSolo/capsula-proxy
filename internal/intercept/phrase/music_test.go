package phrase

import (
	"slices"
	"strings"
	"testing"

	"capsula-proxy/internal/music"
)

func TestMusicQuery(t *testing.T) {
	h := NewMusic(nil, []string{"включи", "поставь"}, nil)
	cases := []struct {
		asr       string
		wantQuery string
		wantOK    bool
	}{
		{"включи кино группа крови", "кино группа крови", true},
		{"Поставь Nirvana", "nirvana", true}, // регистр снимается
		{"включи", "", true},                 // префикс без запроса
		{"сделай погромче", "", false},       // не музыкальная фраза
		{"выключи музыку", "", false},        // не тот префикс
		{"  включи  джаз  ", "джаз", true},   // лишние пробелы
	}
	for _, c := range cases {
		q, ok := h.query(c.asr)
		if ok != c.wantOK || q != c.wantQuery {
			t.Errorf("query(%q) = (%q,%v), want (%q,%v)", c.asr, q, ok, c.wantQuery, c.wantOK)
		}
	}
}

func TestMusicHandleInjectsMedia(t *testing.T) {
	r := music.NewStatic([]music.StaticEntry{
		{Query: "джаз", Track: music.Track{URL: "https://x/y.mp3", Title: "Jazz"}},
	})
	h := NewMusic(r, nil, nil)

	cmds, ok := h.Handle(musicPhrase("включи джаз", "pid1"))
	if !ok || len(cmds) != 1 {
		t.Fatalf("Handle: ok=%v len=%d", ok, len(cmds))
	}
	m, _ := cmds[0].(map[string]any)
	if m["type"] != "media" || m["url"] != "https://x/y.mp3" {
		t.Fatalf("media command wrong: %#v", m)
	}

	// Нет совпадения в резолвере -> фраза пропускается дальше.
	if _, ok := h.Handle(musicPhrase("включи рок", "pid2")); ok {
		t.Fatalf("unmatched query should pass through (ok=false)")
	}
	// Не музыкальная фраза -> тоже мимо.
	if _, ok := h.Handle(&Phrase{ASR: "который час", ID: "pid3"}); ok {
		t.Fatalf("non-music phrase should pass through")
	}
}

// musicPhrase — фраза, которую бэкенд распознал как запрос музыки.
func musicPhrase(asr, id string) *Phrase {
	hint := map[string]any{"type": "hint", "subscription_required_hint": true}
	return &Phrase{ASR: asr, ID: id, Raw: map[string]any{"commands": []any{hint}}}
}

// Бэкенд не счёл фразу музыкой (будильник, таймер) — не ищем, даже если резолвер нашёл бы.
func TestMusicOnlyWhenBackendAsksMusic(t *testing.T) {
	r := &fakeResolver{page: music.Page{Tracks: []music.Track{{URL: "u1"}}}}
	h := NewMusic(r, nil, nil)
	alarm := &Phrase{ASR: "поставь будильник на 7", Raw: map[string]any{"commands": []any{
		map[string]any{"type": "tts", "text": "Будильник установлен"}}}}
	if _, ok := h.Handle(alarm); ok {
		t.Fatal("будильник ушёл в музыку")
	}
	if r.got.Text != "" {
		t.Fatalf("резолвер вызван: %+v", r.got)
	}
	if _, ok := h.Handle(musicPhrase("поставь кино", "p")); !ok {
		t.Fatal("запрос музыки не взят")
	}
	byIntent := &Phrase{ASR: "включи кино", Raw: map[string]any{"skill": "music", "intent": "music.play_track"}}
	if _, ok := h.Handle(byIntent); !ok {
		t.Fatal("music.play_track не взят")
	}
	prev := &Phrase{ASR: "включи предыдущий трек", Raw: map[string]any{"skill": "music", "intent": "music.previous"}}
	if _, ok := h.Handle(prev); ok {
		t.Fatal("music.previous ушёл в поиск трека")
	}
	// «включи мою волну» бэкенд считает радио, но волна узнаётся по своим словам.
	wave := &Phrase{ASR: "включи мою волну", Raw: map[string]any{"skill": "radio", "intent": "radio.play"}}
	if _, ok := h.Handle(wave); !ok {
		t.Fatal("волна не взята")
	}
}

type fakeResolver struct {
	got  music.Request
	page music.Page
}

func (f *fakeResolver) Resolve(req music.Request) (music.Page, error) {
	f.got = req
	return f.page, nil
}

func TestMusicHandleTrackList(t *testing.T) {
	// без Radio от альбома играет первая порция: первая заменяет плейлист, остальные дописываются
	r := &fakeResolver{page: music.Page{
		Tracks: []music.Track{{URL: "u1", Title: "t1"}, {URL: "u2"}, {URL: "u3"}},
		Next:   "album:42:3",
	}}
	h := NewMusic(r, nil, nil)
	cmds, ok := h.Handle(musicPhrase("включи альбом кино группа крови", "pid"))
	if !ok || len(cmds) != 3 {
		t.Fatalf("Handle: ok=%v len=%d", ok, len(cmds))
	}
	if r.got != (music.Request{Kind: music.KindAlbum, Text: "кино группа крови"}) {
		t.Fatalf("request = %+v", r.got)
	}
	for i, c := range cmds {
		m := c.(map[string]any)
		if m["url"] != r.page.Tracks[i].URL || m["append"] != (i > 0) {
			t.Errorf("cmd %d: url=%v append=%v", i, m["url"], m["append"])
		}
	}
}

type fakeRadio struct {
	played  music.Page
	stopped int
	playing bool
	calls   []string
}

func (f *fakeRadio) Play(_ music.Resolver, p music.Page, _ string) string {
	f.played = p
	return "http://127.0.0.1:8098/radio/s1.mp3"
}
func (f *fakeRadio) Stop() { f.stopped++ }
func (f *fakeRadio) act(name string) bool {
	if f.playing {
		f.calls = append(f.calls, name)
	}
	return f.playing
}
func (f *fakeRadio) move(name string) (string, bool) {
	return "http://r/" + name + ".mp3", f.act(name)
}
func (f *fakeRadio) Skip() (string, bool)   { return f.move("skip") }
func (f *fakeRadio) Replay() (string, bool) { return f.move("replay") }
func (f *fakeRadio) Back() (string, bool)   { return f.move("back") }
func (f *fakeRadio) StreamTitle() string    { return "Моя волна" }
func (f *fakeRadio) Playing() (music.Track, bool) {
	return music.Track{ID: "42", Title: "Кино — Группа крови"}, f.act("playing")
}

type fakeLiker chan string

func (f fakeLiker) Like(id string) error { f <- id; return nil }
func TestMusicStreamsAlbumAndWave(t *testing.T) {
	r := &fakeResolver{page: music.Page{Tracks: []music.Track{{URL: "u1"}, {URL: "u2"}}, Next: "wave:2"}}
	rd := &fakeRadio{}
	h := NewMusic(r, nil, rd)

	for asr, title := range map[string]string{"включи мою волну": "Моя волна", "включи альбом кино": "кино"} {
		cmds, ok := h.Handle(musicPhrase(asr, "p1"))
		if !ok || len(cmds) != 1 {
			t.Fatalf("%s: ok=%v, %d команд", asr, ok, len(cmds))
		}
		m := cmds[0].(map[string]any)
		if m["url"] != "http://127.0.0.1:8098/radio/s1.mp3" || m["append"] != false || m["title"] != title {
			t.Fatalf("%s: media %#v", asr, m)
		}
		if rd.played.Next != "wave:2" || len(rd.played.Tracks) != 2 {
			t.Fatalf("%s: в поток ушло %#v", asr, rd.played)
		}
	}

	// Обычный трек останавливает поток и играет одной командой.
	r.page = music.Page{Tracks: []music.Track{{URL: "u9"}}}
	if cmds, _ := h.Handle(musicPhrase("включи джаз", "p2")); len(cmds) != 1 || rd.stopped != 1 {
		t.Fatalf("трек: %d команд, Stop %d раз", len(cmds), rd.stopped)
	}
}

func TestRadioControl(t *testing.T) {
	rd := &fakeRadio{}
	liked := make(fakeLiker, 1)
	h := NewRadioControl(rd, liked, RadioPhrases{
		Skip: []string{"дальше"}, Replay: []string{"заново"},
		Back: []string{"назад", "предыдущий трек"}, Like: []string{"поставь лайк"},
	})
	if _, ok := h.Handle(&Phrase{ASR: "Дальше!"}); ok {
		t.Fatal("поток не играет — фраза не наша")
	}
	rd.playing = true
	for asr, url := range map[string]string{"Дальше!": "skip", "заново": "replay", "Назад.": "back"} {
		cmds, ok := h.Handle(&Phrase{ASR: asr, ID: "p"})
		if !ok || len(cmds) != 1 {
			t.Fatalf("%s: ok=%v cmds=%#v", asr, ok, cmds)
		}
		// новый URL потока заменяет плейлист: колонка сбрасывает буфер
		m := cmds[0].(map[string]any)
		if m["url"] != "http://r/"+url+".mp3" || m["append"] != false || m["title"] != "Моя волна" {
			t.Fatalf("%s: %#v", asr, m)
		}
	}
	if _, ok := h.Handle(&Phrase{ASR: "Предыдущий трёк"}); !ok {
		t.Fatal("ё не нормализовано")
	}
	if cmds, ok := h.Handle(&Phrase{ASR: "Поставь лайк!"}); !ok || cmds == nil || len(cmds) != 0 {
		t.Fatalf("лайк: ok=%v cmds=%#v", ok, cmds)
	}
	if id := <-liked; id != "42" {
		t.Fatalf("лайк %q", id)
	}
	slices.Sort(rd.calls)
	if got := strings.Join(rd.calls, ","); got != "back,back,playing,replay,skip" {
		t.Fatalf("вызовы %s", got)
	}
	if _, ok := h.Handle(&Phrase{ASR: "сделай громче"}); ok {
		t.Fatal("чужая фраза")
	}
	// Фразы нет в списке, но бэкенд понял её как «дальше».
	for intent, act := range map[string]string{"controls.next": "skip", "controls.previous": "back",
		"music.previous": "back", "controls.rewind": "replay"} {
		p := &Phrase{ASR: "как-то по-своему", Raw: map[string]any{"intent": intent}}
		if cmds, ok := h.Handle(p); !ok || cmds[0].(map[string]any)["url"] != "http://r/"+act+".mp3" {
			t.Fatalf("%s: ok=%v %#v", intent, ok, cmds)
		}
	}
}
