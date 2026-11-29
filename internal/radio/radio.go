// Package radio склеивает треки в один бесконечный mp3-поток на локальном
// HTTP-адресе. Колонка получает одну media-команду с этим адресом и играет его
// своим плеером как обычное радио: без очереди, пагинации и вброса фраз.
//
// Поток отдаётся с темпом воспроизведения, не дальше Lead секунд вперёд (pace.go),
// а с CDN качается только то, что отдано. «Дальше»/«назад»/«заново» (jump)
// выдают новый URL того же потока, начинающийся ровно с нового трека: колонка
// получает его новой media-командой и сбрасывает свой буфер (иначе после паузы
// доигрывала бы накопленное). Последние BufferBytes байт потока хранятся,
// чтобы отвечать на переподключение плеера с Range.
package radio

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"capsula-proxy/internal/music"
)

const (
	// DefaultBufferBytes — сколько последних байт потока хранить для Range (~1.7 мин mp3 320).
	DefaultBufferBytes = 4 << 20
	// activeWindow — плеер читал поток не дольше этого назад: значит, поток играет.
	activeWindow = 10 * time.Second
	// maxFails — подряд неоткрывшихся треков, после которых поток кончается.
	maxFails  = 5
	chunkSize = 16 << 10
	peekSize  = 16 << 10 // начало трека для поиска заголовка mp3-кадра
	// rangeTotal — «длина» потока в Content-Range: настоящей нет, а ffmpeg
	// трактует «*» как нулевой размер.
	rangeTotal = int64(1) << 50
)

var errClosed = errors.New("radio: сессия закрыта")

// Station — HTTP-сервер потока. Играет одна сессия; Play заменяет её.
type Station struct {
	Addr        string // host:port, на котором слушает Serve; из него строится URL
	BufferBytes int
	Lead        time.Duration // насколько поток опережает воспроизведение
	NoFeedback  bool          // не слать бэкенду дослушал/пропустил
	UA          string
	HTTP        *http.Client

	mu   sync.Mutex
	sess *session
	seq  int
}

func New(addr string) *Station {
	return &Station{
		Addr:        addr,
		BufferBytes: DefaultBufferBytes,
		Lead:        DefaultLead,
		HTTP: &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: 10 * time.Second,
		}},
	}
}

// Play начинает новый поток из страницы page и её продолжений (через res по
// page.Next) и возвращает URL для media-команды. Прежний поток закрывается.
func (s *Station) Play(res music.Resolver, page music.Page, title string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess != nil {
		s.sess.close()
	}
	s.seq++
	ctx, cancel := context.WithCancel(context.Background())
	s.sess = &session{
		id:     strconv.FormatInt(time.Now().Unix(), 36) + "-" + strconv.Itoa(s.seq),
		st:     s,
		res:    res,
		queue:  append([]music.Track(nil), page.Tracks...),
		next:   page.Next,
		ctx:    ctx,
		stop:   cancel,
		srcGen: -1,
		name:   title,
	}
	if !s.NoFeedback {
		s.sess.rep, _ = res.(music.Reporter)
	}
	log.Printf(">>> radio: новый поток %s (%d трек(ов), next=%q)", s.sess.id, len(page.Tracks), page.Next)
	return s.sess.urlLocked()
}

// Stop закрывает текущий поток (колонке велели играть другое).
func (s *Station) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess != nil {
		s.sess.close()
		s.sess = nil
	}
}

// Skip переключает поток на следующий трек и возвращает URL для новой
// media-команды; false — поток сейчас не играет.
func (s *Station) Skip() (string, bool) { return s.jump(-1) }

// Replay ставит текущий трек сначала.
func (s *Station) Replay() (string, bool) { return s.jump(0) }

// Back возвращает предыдущий трек (на первом — текущий сначала).
func (s *Station) Back() (string, bool) { return s.jump(1) }

func (s *Station) jump(back int) (string, bool) {
	sess := s.current()
	if sess == nil || !sess.active() {
		return "", false
	}
	return sess.jump(back)
}

// StreamTitle — название потока для media-команды («Моя волна», альбом).
func (s *Station) StreamTitle() string {
	if sess := s.current(); sess != nil {
		return sess.name
	}
	return ""
}

// Playing — трек, который сейчас слышно; false — поток не играет.
func (s *Station) Playing() (music.Track, bool) {
	sess := s.current()
	if sess == nil || !sess.active() {
		return music.Track{}, false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	i := sess.clk.audible(time.Now())
	if i < 0 || i >= len(sess.hist) {
		return music.Track{}, false
	}
	return sess.hist[i], true
}

// Status — для /status админки.
func (s *Station) Status() any {
	sess := s.current()
	if sess == nil {
		return map[string]any{"session": nil}
	}
	playing, _ := s.Playing()
	sess.mu.Lock()
	defer sess.mu.Unlock()
	// уже отзвучавшие треки, от последнего к первому
	var heard []string
	for i := min(sess.clk.audible(time.Now()), len(sess.hist)) - 1; i >= 0 && len(heard) < 5; i-- {
		heard = append(heard, sess.hist[i].Title)
	}
	return map[string]any{
		"session": sess.id,
		"name":    sess.name,
		"heard":   heard,
		"playing": playing.Title, // слышно сейчас
		"title":   sess.title,    // качается сейчас (опережает на lead_sec)
		"offset":  sess.base + int64(len(sess.buf)),
		"active":  time.Since(sess.lastRead) < activeWindow,
		"queued":  len(sess.queue),
		"next":    sess.next,
		"ahead_s": sess.clk.timeAt(sess.clk.maxSent) - sess.clk.played,
		"ended":   sess.eof,
	}
}

func (s *Station) current() *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sess
}

// ServeHTTP отдаёт GET /radio/<id>/<jump>.mp3: поток с байта, где начался
// jump-й переход (0 — начало). Устаревший jump — 404, чтобы переподключение
// старого плеера не отняло поток у нового. Первый запрос (без Range или с
// bytes=0-) — 200 без длины, чтобы демуксер не искал теги в конце;
// переподключение с bytes=N- — 206 с фактическим началом.
func (s *Station) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/radio/")
	id, jumpStr, _ := strings.Cut(strings.TrimSuffix(rest, ".mp3"), "/")
	jump, err := strconv.Atoi(jumpStr)
	sess := s.current()
	if !ok || err != nil || sess == nil || sess.id != id {
		http.NotFound(w, r)
		return
	}
	origin, ok := sess.jumpOrigin(jump)
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	sess.attach(cancel)

	want, ranged := parseRange(r.Header.Get("Range"))
	pos := sess.clamp(origin + want)
	h := w.Header()
	h.Set("Content-Type", "audio/mpeg")
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "no-cache")
	if ranged && want > 0 {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", pos-origin, rangeTotal-1, rangeTotal))
		w.WriteHeader(http.StatusPartialContent)
		log.Printf(">>> radio: переподключение с %d (есть с %d)", want, pos-origin)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	rc := http.NewResponseController(w)
	buf := make([]byte, chunkSize)
	for ctx.Err() == nil {
		if d := sess.wait(pos); d > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(d):
			}
		}
		n, err := sess.readAt(pos, buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
			pos += int64(n)
			sess.sent(pos)
		}
		if err != nil {
			if err == io.EOF {
				log.Printf(">>> radio: поток %s кончился", sess.id)
			}
			return
		}
	}
}

func parseRange(h string) (int64, bool) {
	v, ok := strings.CutPrefix(h, "bytes=")
	if !ok {
		return 0, false
	}
	start, _, _ := strings.Cut(v, "-")
	n, err := strconv.ParseInt(strings.TrimSpace(start), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// session — один непрерывный поток: хвост байт для Range и источник (текущий трек).
type session struct {
	id  string
	st  *Station
	res music.Resolver

	ctx  context.Context
	stop context.CancelFunc

	fillMu sync.Mutex // одна закачка за раз
	src    io.Reader  // текущий трек без тегов; под fillMu

	mu       sync.Mutex
	queue    []music.Track
	next     string
	buf      []byte // байты потока с base по base+len(buf)
	base     int64
	eof      bool
	closed   bool
	body     io.Closer // тело текущего трека: Skip/close рвут его
	title    string
	gen      int // растёт на каждый Skip
	srcGen   int // gen, при котором открыт src
	conn     context.CancelFunc
	lastRead time.Time
	fails    int
	clk      clock
	srcRate  float64         // битрейт src, байт/с
	srcFresh bool            // src ещё не попал в поток: на первом байте начать сегмент clk
	seen     map[string]bool // trackKey сыгранных в этом потоке
	dry      int             // порций подряд из одних повторов
	hist     []music.Track   // открытые треки по порядку: «назад» и «что играет»
	nextHist int             // индекс следующего трека истории, len(hist) — читаем очередь
	srcTrack int             // индекс src в hist
	name     string          // название потока для media-команды
	jumps    int             // сколько было переходов: номер актуального URL
	origin   int64           // байт потока, с которого начинается актуальный URL

	// обратная связь по волне (feedback.go)
	rep          music.Reporter // nil — резолвер её не умеет
	playing      bool           // playStart — начало слышимого сегмента
	playStart    int64
	radioStarted bool
}

func (s *session) wait(pos int64) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	d := s.clk.wait(pos, s.st.Lead, now)
	s.trackPlayLocked(now)
	return d
}

func (s *session) sent(pos int64) {
	s.mu.Lock()
	s.clk.sent(pos)
	s.mu.Unlock()
}

func (s *session) close() {
	s.mu.Lock()
	if !s.closed && s.playing {
		s.finishLocked(s.clk.playedAt(time.Now()))
	}
	s.closed = true
	body, conn := s.body, s.conn
	s.mu.Unlock()
	s.stop()
	if body != nil {
		body.Close()
	}
	if conn != nil {
		conn()
	}
}

// attach: колонка читает один поток, старое подключение после переподключения
// только украло бы байты у нового.
func (s *session) attach(cancel context.CancelFunc) {
	s.mu.Lock()
	prev := s.conn
	s.conn = cancel
	s.lastRead = time.Now()
	s.mu.Unlock()
	if prev != nil {
		prev()
	}
}

func (s *session) active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && time.Since(s.lastRead) < activeWindow
}

func (s *session) urlLocked() string {
	return fmt.Sprintf("http://%s/radio/%s/%d.mp3", s.st.Addr, s.id, s.jumps)
}

// jumpOrigin — начало URL номер jump; false — URL устарел.
func (s *session) jumpOrigin(jump int) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.origin, jump == s.jumps
}

// jump начинает новый URL с края потока. back<0 — следующий после слышимого,
// back>=0 — переиграть историю с трека на back назад от слышимого.
func (s *session) jump(back int) (string, bool) {
	s.mu.Lock()
	now := time.Now()
	a := -1
	if i := s.clk.audibleSeg(now); i >= 0 && s.clk.segs[i].start >= s.origin {
		a = s.clk.segs[i].track
	}
	cur, ok := s.histAt(a)
	switch {
	case back < 0:
		if ok {
			s.nextHist = a + 1
		}
		log.Printf(">>> radio: дальше (было %q)", cur.Title)
	case !ok:
		s.mu.Unlock()
		return "", false
	default:
		s.nextHist = max(a-back, 0)
		if back == 0 {
			log.Printf(">>> radio: заново %q", cur.Title)
		} else {
			log.Printf(">>> radio: назад (было %q, играю %q)", cur.Title, s.hist[s.nextHist].Title)
		}
	}
	if s.nextHist < len(s.hist) {
		s.eof, s.fails = false, 0
	}
	if s.playing {
		s.finishLocked(s.clk.playedAt(now))
	}
	s.gen++ // старый src больше не допишется: край потока — начало следующего трека
	body := s.body
	s.jumps++
	s.origin = s.base + int64(len(s.buf))
	// новый плеер начнёт с пустым буфером: всё до края считаем проигранным
	s.clk.played = s.clk.timeAt(s.origin)
	s.clk.last = now
	s.clk.maxSent = max(s.clk.maxSent, s.origin)
	u := s.urlLocked()
	s.mu.Unlock()
	if body != nil {
		body.Close()
	}
	return u, true
}

// clamp — ближайшая позиция, которую можем отдать: вне хранимого хвоста —
// его край.
func (s *session) clamp(off int64) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	end := s.base + int64(len(s.buf))
	return max(s.base, min(off, end))
}

// readAt копирует байты потока с pos; дочитали до края — докачивает.
func (s *session) readAt(pos int64, p []byte) (int, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return 0, errClosed
		}
		s.lastRead = time.Now()
		end := s.base + int64(len(s.buf))
		if pos < s.base {
			s.mu.Unlock()
			return 0, fmt.Errorf("radio: позиция %d уже вытеснена (хвост с %d)", pos, s.base)
		}
		if pos < end {
			n := copy(p, s.buf[pos-s.base:])
			s.mu.Unlock()
			return n, nil
		}
		s.mu.Unlock()
		if err := s.fill(end); err != nil {
			return 0, err
		}
	}
}

// fill дописывает в поток очередную порцию, если край всё ещё at (другое
// подключение могло докачать, пока ждали fillMu).
func (s *session) fill(at int64) error {
	s.fillMu.Lock()
	defer s.fillMu.Unlock()
	chunk := make([]byte, chunkSize)
	for {
		s.mu.Lock()
		closed, eof, end := s.closed, s.eof, s.base+int64(len(s.buf))
		stale := s.src != nil && s.srcGen != s.gen
		s.mu.Unlock()
		switch {
		case closed:
			return errClosed
		case end != at:
			return nil
		case stale:
			s.dropSrc()
			continue
		case eof:
			return io.EOF
		case s.src == nil:
			s.open()
			continue
		}
		n, err := s.src.Read(chunk)
		s.mu.Lock()
		if s.srcGen == s.gen && n > 0 {
			if s.srcFresh {
				s.clk.addSegment(end, s.srcRate, s.srcTrack)
				s.srcFresh = false
			}
			s.appendLocked(chunk[:n])
		} else {
			n = 0
		}
		s.mu.Unlock()
		if err != nil {
			if err == io.EOF {
				s.markDone()
			} else if s.ctx.Err() == nil && !s.skipped() {
				log.Printf("[radio] %q: %v", s.title, err)
			}
			s.dropSrc()
		}
		if n > 0 {
			return nil
		}
	}
}

func (s *session) skipped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srcGen != s.gen
}

func (s *session) appendLocked(p []byte) {
	s.buf = append(s.buf, p...)
	limit := s.st.BufferBytes
	if limit <= 0 {
		limit = DefaultBufferBytes
	}
	if len(s.buf) > limit+limit/4 { // режем пачкой, а не на каждом чанке
		cut := len(s.buf) - limit
		s.buf = append(s.buf[:0:0], s.buf[cut:]...)
		s.base += int64(cut)
	}
}

func (s *session) dropSrc() {
	s.mu.Lock()
	body := s.body
	s.body, s.src = nil, nil
	s.mu.Unlock()
	if body != nil {
		body.Close()
	}
}

// open открывает следующий трек очереди (докачав страницу по next). Нечего
// играть или maxFails треков/порций подряд не открылись — поток кончается (eof).
func (s *session) open() {
	t, idx, err := s.nextTrack()
	if errors.Is(err, errNoTracks) {
		s.mu.Lock()
		s.eof = s.nextHist == len(s.hist)
		s.mu.Unlock()
		return
	}
	var body *resumeBody
	var src *bufio.Reader
	rate, known := 0.0, false
	if err == nil {
		var raw io.ReadCloser
		if raw, err = s.get(t.URL, 0); err == nil {
			body = &resumeBody{s: s, url: t.URL, title: t.Title, body: raw}
		}
	}
	if err == nil {
		src = bufio.NewReaderSize(stripTags(body), peekSize)
		head, _ := src.Peek(peekSize) // короче — трек короткий или ошибка, её вернёт Read
		if rate, known = mp3Rate(head); !known {
			rate = defaultRate
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || idx >= 0 && idx != s.nextHist {
		if body != nil {
			body.Close()
		}
		return
	}
	if err != nil {
		if idx >= 0 {
			s.nextHist++
		} else if s.nextHist < len(s.hist) {
			return // пока открывали трек, поступил переход к истории
		}
		s.fails++
		log.Printf("[radio] %q: %v (подряд %d)", t.Title, err, s.fails)
		if s.fails >= maxFails {
			s.eof = true
		}
		return
	}
	if idx < 0 {
		s.hist = append(s.hist, t)
		idx = len(s.hist) - 1
		if idx != s.nextHist {
			body.Close() // трек из очереди сыграет после выбранных из истории
			return
		}
	}
	s.nextHist++
	s.fails = 0
	s.srcTrack = idx
	s.body, s.src, s.srcGen, s.title = body, src, s.gen, t.Title
	s.srcRate, s.srcFresh = rate, true
	log.Printf(">>> radio: следующий трек %q (%.0f кбит/с, распознан=%v)", t.Title, rate*8/1000, known)
}

var errNoTracks = errors.New("radio: треки кончились")

// maxDryPages — порций подряд из одних повторов, после которых повтор лучше тишины.
const maxDryPages = 3

// nextTrack: сначала треки истории после перехода (idx — их индекс в hist),
// затем очередь (idx=-1) без звучавших в этом потоке; очередь пуста —
// докачивает порцию по next. Волна МТС продолжает по последнему треку и
// охотно возвращает уже сыгранные — их пропускаем.
func (s *session) nextTrack() (music.Track, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if s.closed {
			return music.Track{}, -1, errNoTracks
		}
		if t, ok := s.histAt(s.nextHist); ok {
			return t, s.nextHist, nil
		}
		for len(s.queue) > 0 {
			t := s.queue[0]
			s.queue = s.queue[1:]
			if s.seenTrack(t) {
				continue
			}
			return t, -1, nil
		}
		if s.next == "" || s.res == nil {
			return music.Track{}, -1, errNoTracks
		}
		token := s.next
		s.mu.Unlock()
		page, err := s.res.Resolve(music.Request{Kind: music.KindPage, Text: token})
		s.mu.Lock()
		if err != nil {
			return music.Track{}, -1, fmt.Errorf("порция %q: %w", token, err)
		}
		if len(page.Tracks) == 0 {
			return music.Track{}, -1, fmt.Errorf("порция %q пустая", token)
		}
		s.next = page.Next
		fresh := make([]music.Track, 0, len(page.Tracks))
		for _, t := range page.Tracks {
			if k := trackKey(t); k == "" || !s.seen[k] {
				fresh = append(fresh, t)
			}
		}
		if len(fresh) == 0 {
			if s.dry++; s.dry < maxDryPages {
				log.Printf(">>> radio: порция из одних повторов (%d), беру следующую", len(page.Tracks))
				continue
			}
			log.Printf(">>> radio: %d порций подряд из повторов — играю повторы", s.dry)
			fresh = page.Tracks
			for _, t := range fresh {
				delete(s.seen, trackKey(t))
			}
		}
		s.dry = 0
		s.queue = append(s.queue, fresh...)
		log.Printf(">>> radio: +%d трек(ов) (повторов отброшено %d), next=%q",
			len(fresh), len(page.Tracks)-len(fresh), page.Next)
	}
}

// seenTrack отмечает трек сыгранным; true — он уже звучал в этом потоке.
func (s *session) seenTrack(t music.Track) bool {
	k := trackKey(t)
	if k == "" {
		return false
	}
	if s.seen[k] {
		log.Printf(">>> radio: повтор %q, пропускаю", t.Title)
		return true
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	s.seen[k] = true
	return false
}

func trackKey(t music.Track) string {
	if t.ID != "" {
		return "id:" + t.ID
	}
	if t.Title != "" {
		return "t:" + t.Title
	}
	return ""
}

// get открывает трек с байта off (off>0 — Range). CDN, игнорирующий Range,
// отдаёт 200 с начала — лишнее пропускаем.
func (s *session) get(url string, off int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if s.st.UA != "" {
		req.Header.Set("User-Agent", s.st.UA)
	}
	if off > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
	}
	resp, err := s.st.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusOK && off > 0:
		if _, err := io.CopyN(io.Discard, resp.Body, off); err != nil {
			resp.Body.Close()
			return nil, fmt.Errorf("пропуск %d байт: %w", off, err)
		}
	case resp.StatusCode == http.StatusOK, resp.StatusCode == http.StatusPartialContent && off > 0:
	default:
		resp.Body.Close()
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return resp.Body, nil
}
