package admin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type likeController struct {
	nopController
	err error
}

func (c likeController) Like() (string, error) { return "Трек", c.err }

func TestLike(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{{nil, 200}, {ErrNothingPlaying, 409}, {errors.New("мтс 500"), 502}} {
		srv := httptest.NewServer(Handler(likeController{err: tc.err}, nil, nil, nil, "", ""))
		r, err := http.Post(srv.URL+"/like", "application/json", nil)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != tc.want {
			t.Errorf("err=%v: %d, want %d", tc.err, r.StatusCode, tc.want)
		}
	}
	// без Liker ручки нет
	srv := httptest.NewServer(Handler(nopController{}, nil, nil, nil, "", ""))
	defer srv.Close()
	r, _ := http.Post(srv.URL+"/like", "application/json", nil)
	r.Body.Close()
	if r.StatusCode != 404 && r.StatusCode != 405 {
		t.Errorf("без Liker: %d", r.StatusCode)
	}
}
