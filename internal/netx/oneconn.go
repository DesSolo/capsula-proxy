package netx

import (
	"io"
	"net"
	"sync"
)

// OneConnListener отдаёт одно соединение, затем блокирует Accept до его закрытия.
// Нужен, чтобы http.Server.Serve не вернулся раньше конца запроса: иначе
// вызывающий закроет сокет посреди ответа («closed prematurely»).
type OneConnListener struct {
	c    *closeSignalConn
	used bool
}

func NewOneConnListener(c net.Conn) *OneConnListener {
	return &OneConnListener{c: &closeSignalConn{Conn: c, closed: make(chan struct{})}}
}

func (l *OneConnListener) Accept() (net.Conn, error) {
	if !l.used {
		l.used = true
		return l.c, nil
	}
	<-l.c.closed
	return nil, io.EOF
}

func (l *OneConnListener) Close() error   { return nil }
func (l *OneConnListener) Addr() net.Addr { return l.c.LocalAddr() }

type closeSignalConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *closeSignalConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
