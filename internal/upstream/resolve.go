package upstream

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"

	"golang.org/x/net/dns/dnsmessage"
)

// lookupA спрашивает A-записи host напрямую у server (host:port) по UDP.
// net.Resolver не годится: он читает /etc/hosts, а там host -> 127.0.0.1 (мы сами).
func lookupA(ctx context.Context, server, host string) ([]string, error) {
	name, err := dnsmessage.NewName(dnsFQDN(host))
	if err != nil {
		return nil, err
	}
	id := uint16(rand.Uint32())
	q := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: id, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
	}
	req, err := q.Pack()
	if err != nil {
		return nil, err
	}

	var d net.Dialer
	c, err := d.DialContext(ctx, "udp", server)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	if _, err := c.Write(req); err != nil {
		return nil, err
	}

	buf := make([]byte, 1500)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil, err
		}
		var m dnsmessage.Message
		if err := m.Unpack(buf[:n]); err != nil || m.ID != id || !m.Response {
			continue // чужой/битый пакет — ждём свой до дедлайна
		}
		if m.RCode != dnsmessage.RCodeSuccess {
			return nil, fmt.Errorf("dns %s: %s", server, m.RCode)
		}
		var ips []string
		for _, a := range m.Answers {
			if r, ok := a.Body.(*dnsmessage.AResource); ok {
				ips = append(ips, netip.AddrFrom4(r.A).String())
			}
		}
		if len(ips) == 0 {
			return nil, errors.New("dns " + server + ": нет A-записей")
		}
		return ips, nil
	}
}

func dnsFQDN(h string) string {
	if len(h) > 0 && h[len(h)-1] == '.' {
		return h
	}
	return h + "."
}
