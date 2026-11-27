package phrase

import (
	"log"

	"capsula-proxy/internal/music"
)

// RadioController — управление играющим потоком; false — поток сейчас не играет.
type RadioController interface {
	// Skip/Replay/Back двигают поток и возвращают URL для новой media-команды.
	Skip() (string, bool)
	Replay() (string, bool)
	Back() (string, bool)
	Playing() (music.Track, bool)
	StreamTitle() string
}

// RadioPhrases — фразы управления потоком (точное совпадение после normalize).
// Запасной вариант: skip, back и replay ловятся и по интентам бэкенда (intentActions).
type RadioPhrases struct {
	Skip, Replay, Back, Like []string
}

// RadioControl: в потоке один media-элемент, и штатные «дальше»/«назад» его
// просто остановят. Пока поток играет, такие фразы забирает прокси: двигает
// поток сам и отвечает media-командой с новым URL потока, начинающимся с
// нового трека — колонка сбрасывает буфер, и трек меняется сразу (даже после
// паузы, за которую плеер накачал запас). «Поставь лайк» лайкает слышимый трек
// в библиотеке бэкенда музыки (Liker) и отвечает пустым списком команд. Поток не играет — фраза не наша, ответ бэкенда не трогаем.
//
// «Что играет» голосом так не сделать: tts без stream_id бэкенда колонку
// вешает и перезагружает (проверено 2026-11-13).
type RadioControl struct {
	Radio   RadioController
	Liker   music.Liker       // nil — фразы лайка не наши
	actions map[string]string // normalize(фраза) -> действие
}

// intentActions — интенты бэкенда для управления воспроизведением (сняты с колонки
// 2026-11-27). Лайк пока только по фразам: его интент не снят.
var intentActions = map[string]string{
	"controls.next":     "skip",
	"music.next":        "skip", // по аналогии с music.previous
	"controls.previous": "back",
	"music.previous":    "back", // «верни предыдущий трек»
	"controls.rewind":   "replay",
}

func NewRadioControl(r RadioController, l music.Liker, p RadioPhrases) *RadioControl {
	m := map[string]string{}
	for act, list := range map[string][]string{
		"skip": p.Skip, "replay": p.Replay, "back": p.Back, "like": p.Like,
	} {
		for _, s := range list {
			m[normalize(s)] = act
		}
	}
	return &RadioControl{Radio: r, Liker: l, actions: m}
}

func (*RadioControl) Name() string { return "radioctl" }

func (h *RadioControl) Handle(p *Phrase) ([]any, bool) {
	var (
		url string
		ok  bool
	)
	act := h.actions[normalize(p.ASR)]
	if act == "" {
		act = intentActions[p.Intent()] // любая формулировка, как её понял бэкенд
	}
	switch act {
	case "skip":
		url, ok = h.Radio.Skip()
	case "replay":
		url, ok = h.Radio.Replay()
	case "back":
		url, ok = h.Radio.Back()
	case "like":
		if h.like() {
			return []any{}, true
		}
	}
	if !ok {
		return nil, false
	}
	return []any{MediaCommand(url, h.Radio.StreamTitle(), p.ID, false)}, true
}

// like лайкает слышимый трек в фоне: ответ колонке не ждёт API.
func (h *RadioControl) like() bool {
	if h.Liker == nil {
		return false
	}
	t, ok := h.Radio.Playing()
	if !ok || t.ID == "" {
		return false
	}
	go func() {
		if err := h.Liker.Like(t.ID); err != nil {
			log.Printf("[radio] лайк %q: %v", t.Title, err)
			return
		}
		log.Printf(">>> radio: лайк %q", t.Title)
	}()
	return true
}
