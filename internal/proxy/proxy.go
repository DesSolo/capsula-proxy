// Package proxy маршрутизирует входящие TLS-соединения по ALPN:
//   - h2 (gRPC Speech / голос) -> сырой TCP-сплайс к апстриму, не трогаем;
//   - остальное (http/1.1)     -> терминируем TLS своим сертом и прогоняем
//     ответы через цепочку перехватчиков.
package proxy

import (
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"sync/atomic"

	"capsula-proxy/internal/certs"
	"capsula-proxy/internal/intercept"
	"capsula-proxy/internal/netx"
	"capsula-proxy/internal/upstream"
)

type Server struct {
	SNI          string
	CA           *certs.CA
	Upstream     *upstream.Dialer
	Interceptors *intercept.Live
	Debug        atomic.Bool // переключается reload'ом

	rp *httputil.ReverseProxy
}

func (s *Server) Serve(ln net.Listener) error {
	s.rp = s.newReverseProxy()
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Printf("accept: %v", err)
			continue
		}
		go s.handle(c)
	}
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	hello, pc, err := netx.PeekClientHello(c)
	if err != nil {
		return
	}
	if hello.HasALPN("h2") {
		s.tunnel(pc)
		return
	}
	s.mitm(pc)
}

func (s *Server) tunnel(c net.Conn) {
	up, err := s.Upstream.Dial()
	if err != nil {
		log.Printf("tunnel dial: %v", err)
		return
	}
	defer up.Close()
	done := make(chan struct{}, 2)
	go func() { io.Copy(up, c); done <- struct{}{} }()
	go func() { io.Copy(c, up); done <- struct{}{} }()
	<-done
}

func (s *Server) mitm(c net.Conn) {
	tc := tls.Server(c, &tls.Config{GetCertificate: s.CA.GetCertificate})
	if err := tc.Handshake(); err != nil {
		return
	}
	srv := &http.Server{Handler: s.rp}
	// Блокируется до закрытия conn, см. netx.OneConnListener.
	srv.Serve(netx.NewOneConnListener(tc))
}

func (s *Server) newReverseProxy() *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Director: func(r *http.Request) {
			r.URL.Scheme = "https"
			r.URL.Host = s.SNI
			r.Host = s.SNI
		},
		Transport: &http.Transport{
			DialContext:       s.Upstream.DialContext,
			TLSClientConfig:   &tls.Config{ServerName: s.SNI, InsecureSkipVerify: true},
			ForceAttemptHTTP2: false,
		},
		ModifyResponse: s.modifyResponse,
		ErrorLog:       log.Default(),
	}
}

func (s *Server) modifyResponse(resp *http.Response) error {
	if s.Debug.Load() {
		log.Printf("%s %s -> %d %s", resp.Request.Method, resp.Request.URL.RequestURI(), resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return s.Interceptors.ModifyResponse(resp)
}
