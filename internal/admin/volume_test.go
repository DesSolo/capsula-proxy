package admin

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"capsula-proxy/internal/lapi"
)

type fakeSpeaker struct{ set []int }

func (f *fakeSpeaker) Say(string) error    { return nil }
func (f *fakeSpeaker) Phrase(string) error { return nil }
func (f *fakeSpeaker) SetVolume(n int) error {
	f.set = append(f.set, n)
	return nil
}
func (f *fakeSpeaker) GetVolume() (lapi.Volume, error) {
	return lapi.Volume{Level: 19, Percent: 22}, nil
}
func (f *fakeSpeaker) WatchVolume(ctx context.Context, fn func(lapi.Volume)) error {
	fn(lapi.Volume{Level: 19, Percent: 22})
	fn(lapi.Volume{Level: 50, Percent: 41})
	<-ctx.Done()
	return ctx.Err()
}

type nopController struct{}

func (nopController) Status() any          { return nil }
func (nopController) Reload() (any, error) { return nil, nil }

func TestVolumeRange(t *testing.T) {
	spk := &fakeSpeaker{}
	srv := httptest.NewServer(Handler(nopController{}, spk, nil, nil, "", ""))
	defer srv.Close()
	for body, want := range map[string]int{`{"value":101}`: 400, `{"value":-1}`: 400, `{"value":30}`: 200} {
		r, err := http.Post(srv.URL+"/volume", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s: %d, want %d", body, r.StatusCode, want)
		}
	}
	if len(spk.set) != 1 || spk.set[0] != 30 {
		t.Errorf("SetVolume вызван с %v", spk.set)
	}
}

func TestVolumeStream(t *testing.T) {
	srv := httptest.NewServer(Handler(nopController{}, &fakeSpeaker{}, nil, nil, "", ""))
	defer srv.Close()
	r, err := http.Get(srv.URL + "/volume/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	sc := bufio.NewScanner(r.Body)
	// канал держит только последнее значение, 19 могло схлопнуться — ждём 50
	for sc.Scan() {
		if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok && d == `{"value":50,"percent":41}` {
			return
		}
	}
	t.Fatal("не дождались value 50")
}
