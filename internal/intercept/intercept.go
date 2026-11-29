// Package intercept — цепочка перехватчиков HTTP-ответов апстрима.
//
// Новый перехватчик: реализуй Interceptor и добавь его в Chain в cmd/capsula-proxy.
package intercept

import (
	"bytes"
	"compress/gzip"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
)

// Exchange — пара запрос/ответ с уже распакованным телом ответа.
// Перехватчик меняет Body, при необходимости — заголовки Resp.
type Exchange struct {
	Req  *http.Request
	Resp *http.Response
	Body []byte
}

type Interceptor interface {
	Name() string
	// Match решает по запросу, нужен ли перехват. Тело читается только если
	// совпал хоть один перехватчик, остальное (в т.ч. WebSocket) идёт как есть.
	Match(r *http.Request) bool
	Intercept(ex *Exchange) error
}

type Chain []Interceptor

// ModifyResponse подходит для httputil.ReverseProxy.ModifyResponse.
func (ch Chain) ModifyResponse(resp *http.Response) error {
	var matched []Interceptor
	for _, it := range ch {
		if it.Match(resp.Request) {
			matched = append(matched, it)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	body, err := readBody(resp)
	if err != nil {
		return nil
	}
	ex := &Exchange{Req: resp.Request, Resp: resp, Body: body}
	for _, it := range matched {
		if err := it.Intercept(ex); err != nil {
			log.Printf("intercept %s: %v", it.Name(), err)
		}
	}
	SetBody(resp, ex.Body)
	return nil
}

func readBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	var r io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, err
		}
		r = gz
		resp.Header.Del("Content-Encoding")
	}
	return io.ReadAll(r)
}

// SetBody устанавливает новое тело ответа. Предыдущее тело закрывает вызывающий.
func SetBody(resp *http.Response, b []byte) {
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
	resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
	resp.Header.Del("Content-Encoding")
}
