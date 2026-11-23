package upstream

import (
	"context"
	"errors"
	"log"
	"net"
	"slices"
	"sync"
	"time"
)

// Dialer дозванивается до апстрима на :443. IP берёт из внешнего DNS
// (периодический ре-резолв: VK ротирует адреса).
type Dialer struct {
	Host    string        // имя апстрима, напр. vc.go.mail.ru
	DNS     []string      // внешние DNS host:port
	Refresh time.Duration // период ре-резолва
	Timeout time.Duration

	kick chan struct{}

	mu   sync.Mutex
	res  Resolved
	last Stat
}

// Stat — итог последнего дозвона (для /status).
type Stat struct {
	IP   string    `json:"ip,omitempty"` // куда дозвонились
	At   time.Time `json:"at,omitzero"`
	OKAt time.Time `json:"ok_at,omitzero"` // последний успешный дозвон
	Err  string    `json:"error,omitempty"`
}

// Resolved — итог последнего резолва (для /status).
type Resolved struct {
	IPs  []string  `json:"ips,omitempty"` // последние успешно полученные
	DNS  string    `json:"dns,omitempty"` // какой сервер ответил
	At   time.Time `json:"at,omitzero"`
	OKAt time.Time `json:"ok_at,omitzero"`
	Err  string    `json:"error,omitempty"`
}

func New(host string, dns []string, refresh time.Duration) *Dialer {
	return &Dialer{
		Host: host, DNS: dns, Refresh: refresh,
		Timeout: 5 * time.Second,
		kick:    make(chan struct{}, 1),
	}
}

// Run резолвит сразу и затем раз в Refresh или по запросу из Dial (все IP
// недоступны). Блокирует до отмены ctx.
func (d *Dialer) Run(ctx context.Context) {
	if len(d.DNS) == 0 {
		return
	}
	t := time.NewTicker(d.Refresh)
	defer t.Stop()
	for {
		d.resolve(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-d.kick:
			t.Reset(d.Refresh)
		}
	}
}

func (d *Dialer) resolve(ctx context.Context) {
	var lastErr error
	for _, srv := range d.DNS {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		ips, err := lookupA(c, srv, d.Host)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		slices.Sort(ips)
		now := time.Now()
		d.mu.Lock()
		changed := !slices.Equal(d.res.IPs, ips)
		d.res = Resolved{IPs: ips, DNS: srv, At: now, OKAt: now}
		d.mu.Unlock()
		if changed {
			log.Printf("upstream: %s -> %v (dns %s)", d.Host, ips, srv)
		}
		return
	}
	// Прежние IP не сбрасываем: лучше старые адреса, чем никаких.
	d.mu.Lock()
	d.res.At, d.res.Err = time.Now(), lastErr.Error()
	d.mu.Unlock()
	log.Printf("upstream: резолв %s не удался: %v", d.Host, lastErr)
}

// IPs — последние адреса из DNS, по ним идёт дозвон.
func (d *Dialer) IPs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.res.IPs)
}

func (d *Dialer) Dial() (net.Conn, error) {
	ips := d.IPs()
	if len(ips) == 0 {
		// Первый дозвон может опередить фоновый резолв.
		d.resolve(context.Background())
		ips = d.IPs()
	}
	lastErr := errors.New("upstream: нет ни одного IP (DNS не ответил)")
	for _, ip := range ips {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, "443"), d.Timeout)
		if err == nil {
			d.record(ip, nil)
			return c, nil
		}
		lastErr = err
	}
	d.record("", lastErr)
	d.requestResolve()
	return nil, lastErr
}

func (d *Dialer) requestResolve() {
	select {
	case d.kick <- struct{}{}:
	default:
	}
}

// DialContext подходит для http.Transport.DialContext; адрес игнорируется.
func (d *Dialer) DialContext(context.Context, string, string) (net.Conn, error) {
	return d.Dial()
}

func (d *Dialer) Last() Stat {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.last
}

func (d *Dialer) LastResolve() Resolved {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.res
	r.IPs = slices.Clone(r.IPs)
	return r
}

func (d *Dialer) record(ip string, err error) {
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.last.At = now
	if err != nil {
		d.last.Err = err.Error()
		return
	}
	d.last.IP, d.last.OKAt, d.last.Err = ip, now, ""
}
