package radio

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"capsula-proxy/internal/music"
)

// flakyCDN рвёт каждое соединение после cut байт; Range отдаёт честно.
func flakyCDN(t *testing.T, data []byte, cut int, hits *atomic.Int32) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		off := 0
		if v, ok := parseRange(r.Header.Get("Range")); ok {
			off = int(v)
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(off)+"-"+strconv.Itoa(len(data)-1)+"/"+strconv.Itoa(len(data)))
		}
		rest := data[off:]
		w.Header().Set("Content-Length", strconv.Itoa(len(rest)))
		if off > 0 {
			w.WriteHeader(http.StatusPartialContent)
		}
		if len(rest) <= cut {
			w.Write(rest)
			return
		}
		w.Write(rest[:cut])
		w.(http.Flusher).Flush()
		conn, _, _ := http.NewResponseController(w).Hijack()
		conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestResumeAfterReset(t *testing.T) {
	data := make([]byte, 100000)
	for i := range data {
		data[i] = byte(i % 253)
	}
	var hits atomic.Int32
	cdn := flakyCDN(t, data, 30000, &hits)
	st, _ := newStation(t)
	u := st.Play(nil, music.Page{Tracks: []music.Track{{URL: cdn.URL + "/a", Title: "A"}}}, "")
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(got, data) {
		t.Fatalf("поток %d байт, ждали %d", len(got), len(data))
	}
	if h := hits.Load(); h != 4 {
		t.Fatalf("запросов к CDN %d, ждали 4", h)
	}
}

func TestSkipStopsResume(t *testing.T) {
	var hits atomic.Int32
	cdn := flakyCDN(t, bytes.Repeat([]byte("y"), 100000), 30000, &hits)
	st, _ := newStation(t)
	u := st.Play(nil, music.Page{Tracks: []music.Track{{URL: cdn.URL + "/a"}}}, "")
	sess := st.current()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	io.ReadFull(resp.Body, make([]byte, 100))
	sess.jump(-1)
	io.ReadAll(resp.Body)
	time.Sleep(50 * time.Millisecond)
	if h := hits.Load(); h > 2 {
		t.Fatalf("после skip докачивали: %d запросов", h)
	}
}

type seqResolver map[string]music.Page

func (r seqResolver) Resolve(req music.Request) (music.Page, error) { return r[req.Text], nil }

func playAll(t *testing.T, res music.Resolver, first music.Page) string {
	t.Helper()
	st, _ := newStation(t)
	resp, err := http.Get(st.Play(res, first, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestRepeatsFiltered(t *testing.T) {
	cdn := cdn(t, map[string][]byte{"/a": []byte("A"), "/b": []byte("B"), "/c": []byte("C")})
	A := music.Track{URL: cdn.URL + "/a", ID: "1"}
	B := music.Track{URL: cdn.URL + "/b", ID: "2"}
	C := music.Track{URL: cdn.URL + "/c", ID: "3"}

	got := playAll(t, seqResolver{
		"p2": {Tracks: []music.Track{A, C}, Next: "p3"},
		"p3": {Tracks: []music.Track{B}, Next: ""},
	}, music.Page{Tracks: []music.Track{A, B}, Next: "p2"})
	if got != "ABC" {
		t.Fatalf("поток %q, ждали ABC", got)
	}

	// одни повторы maxDryPages раз подряд — лучше повтор, чем тишина
	got = playAll(t, seqResolver{
		"p2": {Tracks: []music.Track{A}, Next: "p3"},
		"p3": {Tracks: []music.Track{A}, Next: "p4"},
		"p4": {Tracks: []music.Track{A}, Next: ""},
	}, music.Page{Tracks: []music.Track{A}, Next: "p2"})
	if got != "AA" {
		t.Fatalf("поток %q, ждали AA", got)
	}
}
