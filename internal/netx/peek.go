package netx

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"time"
)

// Hello — то, что нужно для маршрутизации соединения.
type Hello struct {
	ServerName string
	ALPN       []string
}

func (h *Hello) HasALPN(proto string) bool {
	for _, p := range h.ALPN {
		if p == proto {
			return true
		}
	}
	return false
}

// PeekClientHello читает ClientHello и возвращает conn, который отдаст
// прочитанные байты заново.
func PeekClientHello(c net.Conn) (*Hello, net.Conn, error) {
	buf := new(bytes.Buffer)
	var hello *Hello
	err := tls.Server(readOnlyConn{r: io.TeeReader(c, buf)}, &tls.Config{
		GetConfigForClient: func(a *tls.ClientHelloInfo) (*tls.Config, error) {
			hello = &Hello{ServerName: a.ServerName, ALPN: a.SupportedProtos}
			return nil, nil
		},
	}).Handshake()
	if hello == nil {
		return nil, nil, err
	}
	return hello, &peekedConn{Conn: c, r: io.MultiReader(buf, c)}, nil
}

type peekedConn struct {
	net.Conn
	r io.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

type readOnlyConn struct{ r io.Reader }

func (c readOnlyConn) Read(p []byte) (int, error)     { return c.r.Read(p) }
func (readOnlyConn) Write(p []byte) (int, error)      { return 0, io.ErrClosedPipe }
func (readOnlyConn) Close() error                     { return nil }
func (readOnlyConn) LocalAddr() net.Addr              { return nil }
func (readOnlyConn) RemoteAddr() net.Addr             { return nil }
func (readOnlyConn) SetDeadline(time.Time) error      { return nil }
func (readOnlyConn) SetReadDeadline(time.Time) error  { return nil }
func (readOnlyConn) SetWriteDeadline(time.Time) error { return nil }
