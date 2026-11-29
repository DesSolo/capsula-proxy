package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"capsula-proxy/internal/config"
	"capsula-proxy/internal/intercept/phrase"
)

func TestRestartRequiredForRadioFeedback(t *testing.T) {
	boot := &config.Config{}
	cur := *boot
	enabled := true
	cur.Music.Radio.Feedback = &enabled
	if got := restartRequired(boot, &cur); len(got) != 0 {
		t.Fatalf("явное значение по умолчанию, нужен рестарт: %v", got)
	}
	disabled := false
	cur.Music.Radio.Feedback = &disabled
	if got := restartRequired(boot, &cur); !slices.Equal(got, []string{"music.radio"}) {
		t.Fatalf("feedback выключен, нужен рестарт: %v", got)
	}
}

type streamBody struct {
	io.Reader
	read   bool
	closed bool
}

func (b *streamBody) Read(p []byte) (int, error) {
	b.read = true
	return b.Reader.Read(p)
}

func (b *streamBody) Close() error {
	b.closed = true
	return nil
}

func TestStreamResponse(t *testing.T) {
	store := phrase.NewStreamStore()
	store.Put("local", []byte("local audio"))
	chain, err := buildChain(&config.Config{}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method string
		id     string
		own    bool
	}{
		{http.MethodGet, "ordinary", false},
		{http.MethodHead, "local", false},
		{http.MethodGet, "local", true},
		{http.MethodGet, "local", false},
	} {
		body := &streamBody{Reader: strings.NewReader("upstream audio")}
		resp := &http.Response{
			Request: httptest.NewRequest(tc.method, "/stream?stream_id="+tc.id, nil),
			Header:  http.Header{"Content-Type": {"audio/ogg"}, "Content-Encoding": {"gzip"}},
			Body:    body,
		}
		replaced := store.ReplaceResponse(resp)
		if !replaced {
			if err := chain.ModifyResponse(resp); err != nil {
				t.Fatal(err)
			}
		}
		if replaced != tc.own || body.read || body.closed != tc.own || (resp.Body != body) != tc.own {
			t.Fatalf("%s %s: подмена %t, тело прочитано %t, закрыто %t", tc.method, tc.id, replaced, body.read, body.closed)
		}
		if replaced {
			got, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || string(got) != "local audio" || resp.ContentLength != 11 ||
				resp.Header.Get("Content-Type") != "audio/ogg; codecs=opus" || resp.Header.Get("Content-Encoding") != "" {
				t.Fatalf("локальный ответ = %q, заголовки %v, ошибка %v", got, resp.Header, err)
			}
		}
	}
}
