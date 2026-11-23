package phrase

import (
	"sync"
	"time"
)

// Entry — одна распознанная фраза и кто её обработал.
type Entry struct {
	At      time.Time `json:"at"`
	ASR     string    `json:"asr"`
	Handler string    `json:"handler"` // Name() сработавшего Handler'а; "" — ушло бэкенду как есть
}

// Journal — последние фразы для админки. Общий для пересборок цепочки на reload.
type Journal struct {
	mu   sync.Mutex
	buf  []Entry
	next int
	full bool
}

func NewJournal(size int) *Journal {
	return &Journal{buf: make([]Entry, size)}
}

func (j *Journal) add(e Entry) {
	if j == nil || len(j.buf) == 0 {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.buf[j.next] = e
	j.next = (j.next + 1) % len(j.buf)
	if j.next == 0 {
		j.full = true
	}
}

// Recent — записи от новых к старым.
func (j *Journal) Recent() []Entry {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	n := j.next
	if j.full {
		n = len(j.buf)
	}
	out := make([]Entry, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, j.buf[(j.next-i+len(j.buf))%len(j.buf)])
	}
	return out
}
