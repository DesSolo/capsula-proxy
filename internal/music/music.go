// Package music резолвит текстовый запрос («nirvana», «альбом кино группа крови»,
// «мою волну») в страницу прямых не-DRM URL и докачивает следующие страницы
// по токену (бесконечная «Моя волна», альбом целиком).
//
// Resolver — точка подключения бэкенда: Static (готовые URL из конфига),
// MTS (МТС Музыка по токену), Chain (по очереди).
package music

import (
	"errors"
	"strings"
)

// Track — то, что колонка в итоге играет.
type Track struct {
	URL   string
	Title string
	ID    string // id в каталоге бэкенда (для фильтра повторов); может быть пуст
	// Batch — batchId порции «Моей волны»; непуст только у треков волны,
	// по нему бэкенд принимает обратную связь (Reporter).
	Batch string
}

// PlayEvent — событие прослушивания трека волны для рекомендаций бэкенда.
type PlayEvent struct {
	Type    PlayEventType
	TrackID string
	Batch   string
	Played  float64 // секунд прослушано (для finished/skip)
}

type PlayEventType string

const (
	RadioStarted  PlayEventType = "radioStarted"
	TrackStarted  PlayEventType = "trackStarted"
	TrackFinished PlayEventType = "trackFinished"
	TrackSkipped  PlayEventType = "skip"
)

// Reporter отправляет бэкенду обратную связь по волне: что звучало,
// дослушано или пропущено.
type Reporter interface {
	Report(ev PlayEvent) error
}

// Report отдаёт событие первому резолверу, который умеет обратную связь.
func (c Chain) Report(ev PlayEvent) error {
	for _, r := range c {
		if rp, ok := r.(Reporter); ok {
			return rp.Report(ev)
		}
	}
	return ErrNoLiker
}

// Page — порция очереди плюс токен следующей страницы. Next="" — продолжения нет.
type Page struct {
	Tracks []Track
	Next   string
}

// Kind — что просили: один трек, альбом, «Моя волна», избранное или продолжение по токену.
type Kind int

const (
	KindTrack Kind = iota
	KindAlbum
	KindWave
	KindPage  // продолжение: Text = токен из Page.Next
	KindLikes // «Мне нравится» владельца токена
)

func (k Kind) String() string {
	switch k {
	case KindAlbum:
		return "album"
	case KindWave:
		return "wave"
	case KindPage:
		return "page"
	case KindLikes:
		return "likes"
	}
	return "track"
}

// Request — разобранный запрос: тип и текст (поиск, или токен для KindPage).
type Request struct {
	Kind    Kind
	Text    string
	Shuffle bool // для KindLikes: вперемешку
}

var (
	waveQueries  = []string{"мою волну", "моя волна", "волну", "волна"}
	likesQueries = []string{"избранное", "мое избранное", "любимое", "мое любимое",
		"любимые треки", "мои любимые треки", "мне нравится", "лайки", "мои лайки"}
	shuffleWords = []string{"вперемешку", "в случайном порядке", "случайное", "случайно"}
	// fillers — слова после глагола, которые не часть названия: «включи песню X».
	fillers = []string{"песню", "песня", "музыку", "трек", "композицию"}
)

// ParseRequest разбирает остаток фразы после глагола: «альбом X» -> KindAlbum,
// «мою волну» -> KindWave, «избранное [вперемешку]» -> KindLikes, остальное -> поиск трека.
func ParseRequest(query string) Request {
	q := strings.ReplaceAll(strings.ToLower(strings.Join(strings.Fields(query), " ")), "ё", "е")
	for _, w := range fillers {
		if rest, ok := strings.CutPrefix(q, w+" "); ok {
			q = rest
			break
		}
	}
	for _, w := range waveQueries {
		if q == w {
			return Request{Kind: KindWave}
		}
	}
	if likes, shuffle := parseLikes(q); likes {
		return Request{Kind: KindLikes, Shuffle: shuffle}
	}
	if rest, ok := strings.CutPrefix(q, "альбом "); ok {
		return Request{Kind: KindAlbum, Text: rest}
	}
	return Request{Kind: KindTrack, Text: q}
}

// parseLikes: запрос — избранное, возможно со словом «вперемешку» в начале или конце.
func parseLikes(q string) (likes, shuffle bool) {
	for _, w := range shuffleWords {
		if rest, ok := strings.CutPrefix(q, w+" "); ok {
			q, shuffle = rest, true
			break
		}
		if rest, ok := strings.CutSuffix(q, " "+w); ok {
			q, shuffle = rest, true
			break
		}
	}
	for _, l := range likesQueries {
		if q == l {
			return true, shuffle
		}
	}
	return false, false
}

// ErrNoMatch — запрос не разрешён (ничего не нашли). Handler трактует это как
// «не наша фраза» и пропускает ответ дальше, не ломая штатное воспроизведение.
var ErrNoMatch = errors.New("music: no match")

// Resolver превращает запрос в страницу треков (минимум один). Реализации: Static, MTS, Chain.
type Resolver interface {
	Resolve(req Request) (Page, error)
}

// StaticEntry — одна запись статического резолвера: подстрока запроса -> трек.
type StaticEntry struct {
	Query string
	Track Track
}

// Static — резолвер без сети: отдаёт заранее заданный URL, если запрос трека
// содержит Query (без учёта регистра). Пагинации нет (Next всегда "").
type Static struct {
	entries []StaticEntry
}

func NewStatic(entries []StaticEntry) *Static { return &Static{entries: entries} }

func (s *Static) Resolve(req Request) (Page, error) {
	if req.Kind != KindTrack {
		return Page{}, ErrNoMatch
	}
	q := strings.ToLower(strings.TrimSpace(req.Text))
	for _, e := range s.entries {
		if e.Query == "" || strings.Contains(q, strings.ToLower(e.Query)) {
			return Page{Tracks: []Track{e.Track}}, nil
		}
	}
	return Page{}, ErrNoMatch
}

// Liker ставит лайк треку в библиотеке бэкенда (id — Track.ID).
type Liker interface {
	Like(trackID string) error
}

// ErrNoLiker — ни один резолвер цепочки не умеет лайки и обратную связь.
var ErrNoLiker = errors.New("music: лайки и обратная связь не поддерживаются")

// Like отдаёт лайк первому резолверу, который умеет лайки.
func (c Chain) Like(trackID string) error {
	for _, r := range c {
		if l, ok := r.(Liker); ok {
			return l.Like(trackID)
		}
	}
	return ErrNoLiker
}

// Chain пробует резолверы по очереди: первый успешный выигрывает, ErrNoMatch
// передаёт ход следующему, иная ошибка — тоже (последняя возвращается наружу).
type Chain []Resolver

func (c Chain) Resolve(req Request) (Page, error) {
	err := ErrNoMatch
	for _, r := range c {
		p, e := r.Resolve(req)
		if e == nil {
			return p, nil
		}
		if !errors.Is(e, ErrNoMatch) {
			err = e
		}
	}
	return Page{}, err
}
