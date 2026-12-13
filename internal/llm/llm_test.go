package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAskExtra(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"choices":[{"message":{"content":"ок"}}]}`))
	}))
	defer srv.Close()
	c := New("k")
	c.BaseURL, c.Model = srv.URL, "glm"
	c.Extra = map[string]any{"thinking": map[string]any{"type": "disabled"}, "model": "чужая"}
	if _, err := c.Ask(context.Background(), nil, "вопрос"); err != nil {
		t.Fatal(err)
	}
	th, _ := got["thinking"].(map[string]any)
	if th["type"] != "disabled" {
		t.Fatalf("thinking = %v", got["thinking"])
	}
	if got["model"] != "glm" {
		t.Fatalf("extra перекрыл model: %v", got["model"])
	}
}

func TestAskRateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c := New("k")
	c.BaseURL = srv.URL
	if _, err := c.Ask(context.Background(), nil, "вопрос"); err != ErrRateLimit {
		t.Fatalf("ожидался лимит, получили %v", err)
	}
}
