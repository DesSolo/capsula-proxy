package radio

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"capsula-proxy/internal/music"
)

func id3v2(payload int) []byte {
	h := []byte{'I', 'D', '3', 4, 0, 0, 0, 0, byte(payload >> 7 & 0x7f), byte(payload & 0x7f)}
	return append(h, bytes.Repeat([]byte{0xEE}, payload)...)
}

func id3v1() []byte {
	b := make([]byte, id3v1Len)
	copy(b, "TAG")
	return b
}

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func TestStripTags(t *testing.T) {
	audio := bytes.Repeat([]byte("frame"), 1000)
	cases := map[string][]byte{
		"оба тега":  cat(id3v2(300), audio, id3v1()),
		"без тегов": audio,
		"только v2": cat(id3v2(5), audio),
		"только v1": cat(audio, id3v1()),
	}
	for name, in := range cases {
		got, err := io.ReadAll(stripTags(iotestHalf(bytes.NewReader(in))))
		if err != nil || !bytes.Equal(got, audio) {
			t.Errorf("%s: err=%v, len=%d want %d", name, err, len(got), len(audio))
		}
	}
	short := []byte("abc")
	if got, _ := io.ReadAll(stripTags(bytes.NewReader(short))); !bytes.Equal(got, short) {
		t.Errorf("короткий: %q", got)
	}
}

// iotestHalf отдаёт данные мелкими кусками, как сеть.
func iotestHalf(r io.Reader) io.Reader { return &smallReader{r} }

type smallReader struct{ r io.Reader }

func (s *smallReader) Read(p []byte) (int, error) {
	if len(p) > 97 {
		p = p[:97]
	}
	return s.r.Read(p)
}

type pageResolver struct{ pages map[string]music.Page }

func (p pageResolver) Resolve(req music.Request) (music.Page, error) {
	pg, ok := p.pages[req.Text]
	if !ok {
		return music.Page{}, music.ErrNoMatch
	}
	return pg, nil
}

func cdn(t *testing.T, files map[string][]byte) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newStation(t *testing.T) (*Station, *httptest.Server) {
	st := New("")
	srv := httptest.NewServer(st)
	t.Cleanup(srv.Close)
	st.Addr = strings.TrimPrefix(srv.URL, "http://")
	return st, srv
}

func TestStreamConcatenatesPages(t *testing.T) {
	a, b, c := bytes.Repeat([]byte("A"), 70000), bytes.Repeat([]byte("B"), 100), bytes.Repeat([]byte("C"), 5000)
	c1 := cdn(t, map[string][]byte{
		"/a": cat(id3v2(50), a, id3v1()),
		"/b": cat(id3v2(10), b),
		"/c": cat(c, id3v1()),
	})
	st, _ := newStation(t)
	res := pageResolver{pages: map[string]music.Page{
		"p2": {Tracks: []music.Track{{URL: c1.URL + "/missing"}, {URL: c1.URL + "/c", Title: "C"}}},
	}}
	u := st.Play(res, music.Page{
		Tracks: []music.Track{{URL: c1.URL + "/a", Title: "A"}, {URL: c1.URL + "/b", Title: "B"}},
		Next:   "p2",
	}, "")
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("status %d, type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	got, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(got, cat(a, b, c)) {
		t.Fatalf("поток %d байт, ждали %d", len(got), len(a)+len(b)+len(c))
	}
}

func TestReconnectWithRange(t *testing.T) {
	a := make([]byte, 200000)
	for i := range a {
		a[i] = byte(i % 251)
	}
	c1 := cdn(t, map[string][]byte{"/a": a})
	st, _ := newStation(t)
	u := st.Play(nil, music.Page{Tracks: []music.Track{{URL: c1.URL + "/a"}}}, "")

	first, _ := http.Get(u)
	head := make([]byte, 1000)
	io.ReadFull(first.Body, head)

	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Range", "bytes=1000-")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(resp.Header.Get("Content-Range"), "bytes 1000-") {
		t.Fatalf("status %d, range %q", resp.StatusCode, resp.Header.Get("Content-Range"))
	}
	rest, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(cat(head, rest), a) {
		t.Fatalf("после переподключения %d байт, ждали %d", len(rest), len(a)-1000)
	}
	first.Body.Close()
}

func TestSkip(t *testing.T) {
	block := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			w.Write([]byte("NEXT"))
			return
		}
		w.Write(bytes.Repeat([]byte("x"), 20000)) // больше peekSize
		w.(http.Flusher).Flush()
		<-block // трек «бесконечный», пока не скипнут
	}))
	t.Cleanup(func() { close(block); slow.Close() })

	st, _ := newStation(t)
	if _, ok := st.Skip(); ok {
		t.Fatal("Skip без потока")
	}
	u := st.Play(nil, music.Page{Tracks: []music.Track{{URL: slow.URL + "/long"}, {URL: slow.URL + "/next"}}}, "")
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	head := make([]byte, 500) // последние 128 байт трека stripper придерживает до EOF
	if _, err := io.ReadFull(resp.Body, head); err != nil {
		t.Fatal(err)
	}
	u2, ok := st.Skip()
	if !ok || u2 == u {
		t.Fatalf("Skip на играющем потоке: %q %v", u2, ok)
	}
	// новый URL начинается ровно со следующего трека: буфер плеера не доигрывает
	if got := get(t, u2); got != "NEXT" {
		t.Fatalf("после skip %q", got)
	}
	// старый URL устарел: его переподключение не отнимет поток у нового
	if resp, err := http.Get(u); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("старый URL: %v %v", resp.StatusCode, err)
	}
}

func TestSkipUsesAudibleTrack(t *testing.T) {
	for _, tc := range []struct {
		name     string
		openNext bool
		reachEOF bool
	}{
		{name: "следующий уже в буфере"},
		{name: "до конца осталось только то, что в буфере", reachEOF: true},
		{name: "после следующего уже открывается ещё один", openNext: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trackA := strings.Repeat("A", 2*chunkSize)
			trackB := strings.Repeat("B", 2*chunkSize)
			trackC := strings.Repeat("C", 2*chunkSize)
			cOpening, releaseC := make(chan struct{}, 1), make(chan struct{})
			cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/a":
					io.WriteString(w, trackA)
				case "/b":
					io.WriteString(w, trackB)
				case "/c":
					select {
					case cOpening <- struct{}{}:
					default:
					}
					select {
					case <-releaseC:
						io.WriteString(w, trackC)
					case <-r.Context().Done():
					}
				}
			}))
			defer cdn.Close()
			st := New("127.0.0.1:8098")
			defer st.Stop()
			page := music.Page{Tracks: []music.Track{
				{Title: "A", URL: cdn.URL + "/a"},
				{Title: "B", URL: cdn.URL + "/b"},
			}}
			want := trackB
			if tc.openNext {
				page.Tracks = append(page.Tracks, music.Track{Title: "C", URL: cdn.URL + "/c"})
				want += trackC
			}
			st.Play(nil, page, "")
			sess := st.current()
			buf := make([]byte, chunkSize)
			var pos int64
			for pos < int64(len(trackA)+len(trackB)) {
				n, err := sess.readAt(pos, buf)
				if err != nil {
					t.Fatal(err)
				}
				pos += int64(n)
				sess.sent(pos)
			}
			if tc.reachEOF {
				if _, err := sess.readAt(pos, buf); err != io.EOF {
					t.Fatalf("конец потока: %v", err)
				}
			}
			var readDone chan error
			if tc.openNext {
				readDone = make(chan error, 1)
				go func() {
					_, err := sess.readAt(pos, buf)
					readDone <- err
				}()
				select {
				case <-cOpening:
				case <-time.After(2 * time.Second):
					t.Fatal("третий трек не начал открываться")
				}
			}
			track, playing := st.Playing()
			if !playing || track.Title != "A" {
				t.Fatalf("слышно %q, ожидался A", track.Title)
			}
			url, ok := st.Skip()
			if !ok {
				t.Fatal("Skip отклонён")
			}
			close(releaseC)
			if readDone != nil {
				if err := <-readDone; err != nil {
					t.Fatal(err)
				}
			}
			rec := httptest.NewRecorder()
			st.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
			if rec.Code != http.StatusOK || rec.Body.String() != want {
				t.Fatalf("после Skip статус %d, начало %.16q, длина %d", rec.Code, rec.Body.String(), rec.Body.Len())
			}
		})
	}
}

// get читает URL потока целиком (до конца потока).
func get(t *testing.T, u string) string {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// open открывает URL потока для чтения по кускам.
func open(t *testing.T, u string) io.Reader {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %d", u, resp.StatusCode)
	}
	return resp.Body
}

func TestPlayReplacesSession(t *testing.T) {
	st, _ := newStation(t)
	old := st.Play(nil, music.Page{}, "")
	st.Play(nil, music.Page{}, "")
	resp, err := http.Get(old)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("старый поток: %d", resp.StatusCode)
	}
}

// readUntil читает r, пока в прочитанном не появится want; возвращает прочитанное.
func readUntil(t *testing.T, r io.Reader, want string) string {
	t.Helper()
	var got []byte
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			got = append(got, buf[:n]...)
			if strings.Contains(string(got), want) || err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case err := <-done:
		if !strings.Contains(string(got), want) {
			t.Fatalf("нет %q в %d байт: %v", want, len(got), err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("не дождались %q", want)
	}
	return string(got)
}

func TestBackReplayPlaying(t *testing.T) {
	block := make(chan struct{})
	var longHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			w.Write(bytes.Repeat([]byte("A"), 2000))
			return
		}
		n := longHits.Add(1)
		w.Write(bytes.Repeat([]byte{byte('0' + n)}, 20000))
		w.(http.Flusher).Flush()
		<-block
	}))
	t.Cleanup(func() { close(block); srv.Close() })

	st, _ := newStation(t)
	t.Cleanup(st.Stop) // иначе обработчик ждёт бесконечный трек и srv.Close висит
	_, back := st.Back()
	_, replay := st.Replay()
	if _, ok := st.Playing(); ok || back || replay {
		t.Fatal("без потока команды не наши")
	}
	u := st.Play(nil, music.Page{Tracks: []music.Track{
		{URL: srv.URL + "/a", Title: "A"}, {URL: srv.URL + "/long", Title: "Long"},
	}}, "")
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	readUntil(t, resp.Body, "1111")
	time.Sleep(100 * time.Millisecond) // A (0.05 с звука) доиграло
	if tr, ok := st.Playing(); !ok || tr.Title != "Long" {
		t.Fatalf("Playing = %+v, %v", tr, ok)
	}

	u2, ok := st.Replay()
	if !ok {
		t.Fatal("Replay не сработал")
	}
	if got := readUntil(t, open(t, u2), "2222"); got[0] != '2' { // Long открыт заново
		t.Fatalf("после «заново» %.20q", got)
	}

	u3, ok := st.Back()
	if !ok {
		t.Fatal("Back не сработал")
	}
	got := readUntil(t, open(t, u3), "3333") // A, затем снова Long
	if !strings.HasPrefix(got, strings.Repeat("A", 2000)) {
		t.Fatalf("после «назад» нет A: %.80q", got)
	}
}

// reportResolver — резолвер с обратной связью: события в канал.
type reportResolver chan music.PlayEvent

func (reportResolver) Resolve(music.Request) (music.Page, error) {
	return music.Page{}, music.ErrNoMatch
}
func (r reportResolver) Report(ev music.PlayEvent) error { r <- ev; return nil }

func TestWaveFeedback(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			w.Write(bytes.Repeat([]byte("A"), 4000))
		case "/c":
			w.Write(bytes.Repeat([]byte("C"), 4000))
		default:
			w.Write(bytes.Repeat([]byte("1"), 20000))
			w.(http.Flusher).Flush()
			<-block
		}
	}))
	t.Cleanup(func() { close(block); srv.Close() })

	st, _ := newStation(t)
	t.Cleanup(st.Stop)
	events := make(reportResolver, 16)
	u := st.Play(events, music.Page{Tracks: []music.Track{
		{URL: srv.URL + "/a", ID: "a", Batch: "b"},
		{URL: srv.URL + "/long", ID: "long", Batch: "b"},
		{URL: srv.URL + "/c", ID: "c", Batch: "b"},
	}}, "")
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	// события замечаются на отдаче чанков; здесь отдача стоит — дёргаем часы сами
	tick := func(d time.Duration) { time.Sleep(d); st.current().wait(0) }

	readUntil(t, resp.Body, "1111")
	tick(150 * time.Millisecond) // A (0.1 с звука) доиграло, слышно long
	u2, _ := st.Skip()           // long оборван; новый URL — сразу c
	if got := readUntil(t, open(t, u2), "CCCC"); got[0] != 'C' {
		t.Fatalf("после skip %.20q", got)
	}
	tick(50 * time.Millisecond)

	want := []string{"radioStarted:", "trackStarted:a", "trackFinished:a", "trackStarted:long",
		"skip:long", "trackStarted:c"}
	var got []string
	for range want {
		select {
		case ev := <-events:
			if ev.Batch != "b" {
				t.Errorf("batch %q", ev.Batch)
			}
			got = append(got, string(ev.Type)+":"+ev.TrackID)
			if ev.Type == music.TrackFinished && (ev.Played < 0.09 || ev.Played > 0.11) {
				t.Errorf("a прослушан %.3f с, ждали 0.1", ev.Played)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("событий %v, ждали %v", got, want)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("события %v, ждали %v", got, want)
	}
}
