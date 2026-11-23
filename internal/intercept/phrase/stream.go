package phrase

import (
	"net/http"
	"sync"

	"capsula-proxy/internal/intercept"
)

// StreamStore связывает stream_id ожидаемой TTS-фразы с аудио, которое надо
// отдать вместо серверного. Заполняется на /phrase/result (AudioSay),
// читается на /stream (StreamSay).
type StreamStore struct {
	mu  sync.Mutex
	m   map[string][]byte
	max int
}

func NewStreamStore() *StreamStore {
	return &StreamStore{m: map[string][]byte{}, max: 64}
}

func (s *StreamStore) Put(streamID string, audio []byte) {
	if streamID == "" || audio == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.m) >= s.max { // не копим вечно
		s.m = map[string][]byte{}
	}
	s.m[streamID] = audio
}

func (s *StreamStore) Take(streamID string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.m[streamID]
	if ok {
		delete(s.m, streamID)
	}
	return a, ok
}

// StreamSay отдаёт наш звук на GET /stream, если его stream_id помечен в сторе.
type StreamSay struct {
	store *StreamStore
}

func NewStreamSay(store *StreamStore) *StreamSay { return &StreamSay{store: store} }

func (*StreamSay) Name() string { return "stream" }

func (*StreamSay) Match(r *http.Request) bool { return r.URL.Path == "/stream" }

func (s *StreamSay) Intercept(ex *intercept.Exchange) error {
	sid := ex.Req.URL.Query().Get("stream_id")
	audio, ok := s.store.Take(sid)
	if !ok {
		return nil
	}
	ex.Body = audio
	ex.Resp.Header.Set("Content-Type", "audio/ogg; codecs=opus")
	return nil
}
