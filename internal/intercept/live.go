package intercept

import (
	"net/http"
	"sync/atomic"
)

// Live — Chain, которую можно подменить на лету (reload конфига).
// Запросы в полёте дорабатывают на старой цепочке.
type Live struct {
	p atomic.Pointer[Chain]
}

func NewLive(ch Chain) *Live {
	l := &Live{}
	l.Store(ch)
	return l
}

func (l *Live) Store(ch Chain) { l.p.Store(&ch) }

func (l *Live) Load() Chain { return *l.p.Load() }

func (l *Live) ModifyResponse(resp *http.Response) error {
	return l.Load().ModifyResponse(resp)
}
