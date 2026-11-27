package music

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestFileInfoSign(t *testing.T) {
	// Эталон: python hmac/sha256/b64encode(...).rstrip("=") как в ma-provider-kion-music.
	got := fileInfoSign("1700000000", "12345", "lossless", "mp3,aac", "raw")
	const want = "zOBSfKfL6KRuYF+Yxfp1msQ49ejDvu74Hkd7Fnxaecg"
	if got != want {
		t.Fatalf("sign = %q, want %q", got, want)
	}
}

func newTestMTS(t *testing.T, h http.HandlerFunc) *MTS {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	m := NewMTS("tok")
	m.BaseURL = srv.URL
	m.now = func() time.Time { return time.Unix(1700000000, 0) }
	return m
}

func TestMTSResolve(t *testing.T) {
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "OAuth tok" || r.Header.Get("X-Yandex-Music-Client") == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case "/search":
			if q.Get("text") != "кино группа крови" || q.Get("type") != "track" {
				t.Errorf("search query: %v", q)
			}
			w.Write([]byte(`{"result":{"tracks":{"results":[
				{"id":"777","title":"Группа крови","artists":[{"name":"Кино"}]}]}}}`))
		case "/get-file-info":
			want := fileInfoSign("1700000000", "777", "lossless", "mp3", "raw")
			if q.Get("trackId") != "777" || q.Get("sign") != want || q.Get("transports") != "raw" {
				t.Errorf("get-file-info query: %v", q)
			}
			w.Write([]byte(`{"result":{"downloadInfo":{"url":"https://cdn/x.mp3","codec":"mp3"}}}`))
		default:
			http.NotFound(w, r)
		}
	})

	pg, err := m.Resolve(Request{Text: "кино группа крови"})
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Tracks) != 1 || pg.Next != "" {
		t.Fatalf("page = %+v", pg)
	}
	if tr := pg.Tracks[0]; tr.URL != "https://cdn/x.mp3" || tr.Title != "Кино — Группа крови" {
		t.Fatalf("track = %+v", tr)
	}
}

func TestMTSResolveNoResults(t *testing.T) {
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"result":{"tracks":null}}`))
	})
	if _, err := m.Resolve(Request{Text: "абракадабра"}); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("err = %v, want ErrNoMatch", err)
	}
}

func TestMTSResolveEncrypted(t *testing.T) {
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			w.Write([]byte(`{"result":{"tracks":{"results":[{"id":1,"title":"x"}]}}}`))
			return
		}
		w.Write([]byte(`{"result":{"downloadInfo":{"url":"https://cdn/x","codec":"flac-mp4","key":"k"}}}`))
	})
	if _, err := m.Resolve(Request{Text: "x"}); err == nil || errors.Is(err, ErrNoMatch) {
		t.Fatalf("encrypted stream must be a hard error, got %v", err)
	}
}

func TestChain(t *testing.T) {
	a := NewStatic([]StaticEntry{{Query: "тест", Track: Track{URL: "a"}}})
	b := NewStatic([]StaticEntry{{Query: "джаз", Track: Track{URL: "b"}}})
	c := Chain{a, b}
	if tr, _ := c.Resolve(Request{Text: "тест"}); len(tr.Tracks) != 1 || tr.Tracks[0].URL != "a" {
		t.Fatalf("got %+v", tr)
	}
	if tr, _ := c.Resolve(Request{Text: "джаз"}); len(tr.Tracks) != 1 || tr.Tracks[0].URL != "b" {
		t.Fatalf("got %+v", tr)
	}
	if _, err := c.Resolve(Request{Text: "рок"}); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("err = %v", err)
	}
	// Статика отвечает только на поиск трека.
	if _, err := c.Resolve(Request{Kind: KindAlbum, Text: "тест"}); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("album via static: err = %v", err)
	}
}

func TestParseRequest(t *testing.T) {
	cases := []struct {
		in   string
		want Request
	}{
		{"кино группа крови", Request{Kind: KindTrack, Text: "кино группа крови"}},
		{"Альбом  Кино Группа крови", Request{Kind: KindAlbum, Text: "кино группа крови"}},
		{"мою волну", Request{Kind: KindWave}},
		{"Моя Волна", Request{Kind: KindWave}},
		{"волну", Request{Kind: KindWave}},
		{"девятый вал волна", Request{Kind: KindTrack, Text: "девятый вал волна"}},
		{"альбом", Request{Kind: KindTrack, Text: "альбом"}},
		{"избранное", Request{Kind: KindLikes}},
		{"Моё избранное", Request{Kind: KindLikes}},
		{"мне нравится", Request{Kind: KindLikes}},
		{"избранное вперемешку", Request{Kind: KindLikes, Shuffle: true}},
		{"случайное избранное", Request{Kind: KindLikes, Shuffle: true}},
		{"мои лайки в случайном порядке", Request{Kind: KindLikes, Shuffle: true}},
		{"избранное кино", Request{Kind: KindTrack, Text: "избранное кино"}},
		{"вперемешку", Request{Kind: KindTrack, Text: "вперемешку"}},
		{"песню sigma boy", Request{Kind: KindTrack, Text: "sigma boy"}},
		{"музыку кино", Request{Kind: KindTrack, Text: "кино"}},
		{"песню", Request{Kind: KindTrack, Text: "песню"}}, // название из одного слова
	}
	for _, c := range cases {
		if got := ParseRequest(c.in); got != c.want {
			t.Errorf("ParseRequest(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

// fileInfoByID отдаёт ссылку https://cdn/<id>.mp3; id из drm — зашифрованный поток.
func fileInfoByID(w http.ResponseWriter, r *http.Request, drm string) {
	id := r.URL.Query().Get("trackId")
	if id == drm {
		w.Write([]byte(`{"result":{"downloadInfo":{"url":"https://cdn/x","codec":"flac-mp4","key":"k"}}}`))
		return
	}
	w.Write([]byte(`{"result":{"downloadInfo":{"url":"https://cdn/` + id + `.mp3","codec":"mp3"}}}`))
}

func trackURLs(trs []Track) []string {
	out := make([]string, len(trs))
	for i, t := range trs {
		out[i] = t.URL
	}
	return out
}

func TestMTSResolveAlbum(t *testing.T) {
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/search":
			if q.Get("type") != "album" || q.Get("text") != "кино группа крови" {
				t.Errorf("search query: %v", q)
			}
			w.Write([]byte(`{"result":{"albums":{"results":[{"id":42,"title":"Группа крови"}]}}}`))
		case "/albums/42/with-tracks":
			w.Write([]byte(`{"result":{"id":42,"volumes":[
				[{"id":"1","title":"a","artists":[{"name":"Кино"}]},
				 {"id":"2","title":"b","available":false},
				 {"id":"3","title":"c"}],
				[{"id":"4","title":"d"},{"id":"5","title":"e"}]]}}`))
		case "/get-file-info":
			fileInfoByID(w, r, "3")
		default:
			http.NotFound(w, r)
		}
	})
	m.Limit = 3

	pg, err := m.Resolve(Request{Kind: KindAlbum, Text: "кино группа крови"})
	if err != nil {
		t.Fatal(err)
	}
	// Играбельны {1,3,4,5} (2 недоступен). Страница 3 = [1,3,4], 3 под DRM выпадает -> {1,4}.
	got := trackURLs(pg.Tracks)
	want := []string{"https://cdn/1.mp3", "https://cdn/4.mp3"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("urls = %v, want %v", got, want)
	}
	if pg.Tracks[0].Title != "Кино — a" {
		t.Fatalf("title = %q", pg.Tracks[0].Title)
	}
	if pg.Next != "album:42:3" { // в альбоме 4 играбельных трека, отдали 3 -> есть продолжение
		t.Fatalf("next = %q", pg.Next)
	}

	// Продолжение по токену: следующая страница альбома (трек 5), дальше пусто.
	pg2, err := m.Resolve(Request{Kind: KindPage, Text: pg.Next})
	if err != nil {
		t.Fatal(err)
	}
	if got := trackURLs(pg2.Tracks); len(got) != 1 || got[0] != "https://cdn/5.mp3" {
		t.Fatalf("page2 urls = %v", got)
	}
	if pg2.Next != "" {
		t.Fatalf("page2 next = %q, want empty", pg2.Next)
	}
}

func TestMTSResolveWave(t *testing.T) {
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rotor/station/user:onyourwave/tracks":
			w.Write([]byte(`{"result":{"batchId":"b","sequence":[
				{"type":"track","track":{"id":"10","title":"x"}},
				{"type":"track","track":{"id":"11","title":"y"}}]}}`))
		case "/get-file-info":
			fileInfoByID(w, r, "")
		default:
			http.NotFound(w, r)
		}
	})
	pg, err := m.Resolve(Request{Kind: KindWave})
	if err != nil {
		t.Fatal(err)
	}
	got := trackURLs(pg.Tracks)
	if len(got) != 2 || got[0] != "https://cdn/10.mp3" || got[1] != "https://cdn/11.mp3" {
		t.Fatalf("urls = %v", got)
	}
	if pg.Next != "wave:11" { // волна бесконечна: next всегда непуст (id последнего трека)
		t.Fatalf("next = %q", pg.Next)
	}
	if pg.Tracks[0].Batch != "b" || pg.Tracks[1].Batch != "b" {
		t.Fatalf("batch не дошёл до треков: %+v", pg.Tracks)
	}
}

func TestMTSWaveContinuationSkipsRepeat(t *testing.T) {
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rotor/station/user:onyourwave/tracks":
			if r.URL.Query().Get("queue") != "11" {
				t.Errorf("queue param = %q, want 11", r.URL.Query().Get("queue"))
			}
			// Станция снова начинает с 11 (повтор предыдущего) — его пропускаем.
			w.Write([]byte(`{"result":{"sequence":[
				{"track":{"id":"11","title":"y"}},
				{"track":{"id":"12","title":"z"}}]}}`))
		case "/get-file-info":
			fileInfoByID(w, r, "")
		default:
			http.NotFound(w, r)
		}
	})
	pg, err := m.Resolve(Request{Kind: KindPage, Text: "wave:11"})
	if err != nil {
		t.Fatal(err)
	}
	if got := trackURLs(pg.Tracks); len(got) != 1 || got[0] != "https://cdn/12.mp3" {
		t.Fatalf("urls = %v (повтор 11 должен быть отброшен)", got)
	}
	if pg.Next != "wave:12" {
		t.Fatalf("next = %q", pg.Next)
	}
}

func TestMTSResolveAlbumAllDRM(t *testing.T) {
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			w.Write([]byte(`{"result":{"albums":{"results":[{"id":"7"}]}}}`))
		case "/albums/7/with-tracks":
			w.Write([]byte(`{"result":{"volumes":[[{"id":"1"}]]}}`))
		default:
			fileInfoByID(w, r, "1")
		}
	})
	if _, err := m.Resolve(Request{Kind: KindAlbum, Text: "x"}); err == nil || errors.Is(err, ErrNoMatch) {
		t.Fatalf("all-DRM album must be a hard error, got %v", err)
	}
}

func TestMTSLike(t *testing.T) {
	var statusHits, likes int
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "OAuth tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/account/status":
			statusHits++
			w.Write([]byte(`{"result":{"account":{"uid":1234567890}}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/users/1234567890/likes/tracks/add-multiple":
			if r.FormValue("track-ids") != "42" {
				t.Errorf("track-ids = %q", r.FormValue("track-ids"))
			}
			likes++
			w.Write([]byte(`{"result":{"revision":7}}`))
		default:
			http.NotFound(w, r)
		}
	})
	for range 2 {
		if err := m.Like("42"); err != nil {
			t.Fatal(err)
		}
	}
	if statusHits != 1 || likes != 2 {
		t.Fatalf("status %d раз (uid кэшируется), лайков %d", statusHits, likes)
	}
	if err := (Chain{NewStatic(nil)}).Like("1"); !errors.Is(err, ErrNoLiker) {
		t.Fatalf("цепочка без лайков: %v", err)
	}
}

func TestMTSReport(t *testing.T) {
	var got []map[string]any
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/rotor/station/user:onyourwave/feedback" ||
			r.URL.Query().Get("batch-id") != "b1" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("запрос %s %s", r.Method, r.URL)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		got = append(got, body)
		w.Write([]byte(`{"result":"ok"}`))
	})
	for _, ev := range []PlayEvent{
		{Type: RadioStarted, Batch: "b1"},
		{Type: TrackFinished, TrackID: "42", Batch: "b1", Played: 183.5},
	} {
		if err := m.Report(ev); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 || got[0]["type"] != "radioStarted" || got[0]["from"] == nil || got[0]["trackId"] != nil ||
		got[0]["timestamp"] != "2023-11-14T22:13:20.000Z" {
		t.Fatalf("radioStarted: %v", got)
	}
	if got[1]["type"] != "trackFinished" || got[1]["trackId"] != "42" || got[1]["totalPlayedSeconds"] != 183.5 {
		t.Fatalf("trackFinished: %v", got[1])
	}
}

func TestMTSResolveLikes(t *testing.T) {
	var batches []string
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/account/status":
			w.Write([]byte(`{"result":{"account":{"uid":1234567890}}}`))
		case r.URL.Path == "/users/1234567890/likes/tracks":
			w.Write([]byte(`{"result":{"library":{"uid":1234567890,"tracks":[
				{"id":"1","albumId":"10"},{"id":"2","albumId":"20"},{"id":"3"},
				{"id":"4","albumId":"40"},{"id":"5","albumId":"50"}]}}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/tracks":
			r.ParseForm()
			ids := r.PostForm.Get("track-ids")
			batches = append(batches, ids)
			var out []string
			for _, id := range strings.Split(ids, ",") {
				id, _, _ = strings.Cut(id, ":")
				avail := id != "2" && id != "3" // 2 и 3 сняты с каталога
				out = append(out, fmt.Sprintf(`{"id":%q,"title":"t%s","available":%v}`, id, id, avail))
			}
			w.Write([]byte(`{"result":[` + strings.Join(out, ",") + `]}`))
		case r.URL.Path == "/get-file-info":
			fileInfoByID(w, r, "")
		default:
			http.NotFound(w, r)
		}
	})
	m.Limit = 2

	pg, err := m.Resolve(Request{Kind: KindLikes})
	if err != nil {
		t.Fatal(err)
	}
	if got := trackURLs(pg.Tracks); len(got) != 1 || got[0] != "https://cdn/1.mp3" || pg.Next != "likes:2:0" {
		t.Fatalf("page1 = %v next %q", got, pg.Next)
	}
	pg2, err := m.Resolve(Request{Kind: KindPage, Text: pg.Next})
	if err != nil {
		t.Fatal(err)
	}
	if got := trackURLs(pg2.Tracks); len(got) != 1 || got[0] != "https://cdn/4.mp3" || pg2.Next != "likes:4:0" {
		t.Fatalf("page2 = %v next %q", got, pg2.Next)
	}
	if !reflect.DeepEqual(batches, []string{"1:10,2:20", "3,4:40"}) {
		t.Fatalf("batches = %v", batches)
	}
}

func TestMTSLikesSkipsUnavailablePage(t *testing.T) {
	var batches []string
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/account/status":
			w.Write([]byte(`{"result":{"account":{"uid":1}}}`))
		case "/users/1/likes/tracks":
			w.Write([]byte(`{"result":{"library":{"tracks":[{"id":"1"},{"id":"2"},{"id":"3"}]}}}`))
		case "/tracks":
			r.ParseForm()
			ids := r.PostForm.Get("track-ids")
			batches = append(batches, ids)
			var out []string
			for _, id := range strings.Split(ids, ",") {
				out = append(out, fmt.Sprintf(`{"id":%q,"available":%v}`, id, id == "3"))
			}
			w.Write([]byte(`{"result":[` + strings.Join(out, ",") + `]}`))
		case "/get-file-info":
			fileInfoByID(w, r, "")
		}
	})
	m.Limit = 2
	// Первая порция [1,2] целиком недоступна — добираем [3], поток не рвётся.
	pg, err := m.Resolve(Request{Kind: KindLikes})
	if err != nil {
		t.Fatal(err)
	}
	if got := trackURLs(pg.Tracks); len(got) != 1 || got[0] != "https://cdn/3.mp3" || pg.Next != "" {
		t.Fatalf("page = %v next %q", got, pg.Next)
	}
	want := []string{"1,2", "3"}
	if !reflect.DeepEqual(batches, want) {
		t.Fatalf("batches = %v, want %v", batches, want)
	}
}

func TestMTSLikesShuffleStable(t *testing.T) {
	m := newTestMTS(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/account/status":
			w.Write([]byte(`{"result":{"account":{"uid":1}}}`))
		case "/users/1/likes/tracks":
			var ids []string
			for i := 1; i <= 20; i++ {
				ids = append(ids, fmt.Sprintf(`{"id":"%d"}`, i))
			}
			w.Write([]byte(`{"result":{"library":{"tracks":[` + strings.Join(ids, ",") + `]}}}`))
		case "/tracks":
			r.ParseForm()
			var out []string
			for _, id := range strings.Split(r.PostForm.Get("track-ids"), ",") {
				out = append(out, fmt.Sprintf(`{"id":%q}`, id))
			}
			w.Write([]byte(`{"result":[` + strings.Join(out, ",") + `]}`))
		case "/get-file-info":
			fileInfoByID(w, r, "")
		}
	})
	m.Limit = 5
	seen := map[string]bool{}
	var order []string
	pg, err := m.Resolve(Request{Kind: KindLikes, Shuffle: true})
	for err == nil {
		for _, tr := range pg.Tracks {
			if seen[tr.ID] {
				t.Fatalf("повтор %s: страницы перемешаны по-разному", tr.ID)
			}
			seen[tr.ID] = true
			order = append(order, tr.ID)
		}
		if pg.Next == "" {
			break
		}
		pg, err = m.Resolve(Request{Kind: KindPage, Text: pg.Next})
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(order) != 20 || strings.Join(order[:5], ",") == "1,2,3,4,5" {
		t.Fatalf("order = %v", order)
	}
}
