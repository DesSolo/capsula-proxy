package radio

import (
	"io"
	"log"
	"sync"
)

// maxResumes — подряд неудачных докачек, после которых трек бросаем.
const maxResumes = 3

// resumeBody — тело трека с CDN, которое после обрыва докачивается с того же
// байта (Range). Поток читается со скоростью воспроизведения, и CDN рвёт такие
// медленные соединения примерно каждые 20 с; без докачки трек обрывался бы.
// Close (Skip, конец сессии) докачку запрещает.
type resumeBody struct {
	s     *session
	url   string
	title string
	off   int64 // байт тела прочитано; трогает только читатель
	fails int

	mu     sync.Mutex
	body   io.ReadCloser
	closed bool
}

func (r *resumeBody) Read(p []byte) (int, error) {
	for {
		r.mu.Lock()
		body, closed := r.body, r.closed
		r.mu.Unlock()
		if closed {
			return 0, io.ErrClosedPipe
		}
		n, err := body.Read(p)
		r.off += int64(n)
		if n > 0 {
			r.fails = 0
		}
		if err == nil || err == io.EOF {
			return n, err
		}
		if rerr := r.resume(err); rerr != nil {
			return n, rerr
		}
		if n > 0 {
			return n, nil
		}
	}
}

func (r *resumeBody) resume(cause error) error {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed || r.s.ctx.Err() != nil {
		return cause
	}
	if r.fails >= maxResumes {
		return cause
	}
	r.fails++
	nb, err := r.s.get(r.url, r.off)
	if err != nil {
		log.Printf("[radio] %q: докачка с %d: %v (после %v)", r.title, r.off, err, cause)
		return cause
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		nb.Close()
		return io.ErrClosedPipe
	}
	old := r.body
	r.body = nb
	r.mu.Unlock()
	old.Close()
	log.Printf(">>> radio: докачка %q с %d (%v)", r.title, r.off, cause)
	return nil
}

func (r *resumeBody) Close() error {
	r.mu.Lock()
	r.closed = true
	body := r.body
	r.mu.Unlock()
	return body.Close()
}
