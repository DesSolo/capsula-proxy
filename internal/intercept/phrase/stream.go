package phrase

import (
	"net/http"
	"sync"

	"capsula-proxy/internal/intercept"
)

// StreamStore связывает stream_id ожидаемой TTS-фразы с аудио, которое надо
// отдать вместо серверного. Заполняется на /phrase/result (AudioSay),
// читается на /stream.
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

// ReplaceResponse отдаёт наш звук на GET /stream, если его stream_id есть в сторе.
func (s *StreamStore) ReplaceResponse(resp *http.Response) bool {
	req := resp.Request
	if req.Method != http.MethodGet || req.URL.Path != "/stream" {
		return false
	}
	audio, ok := s.Take(req.URL.Query().Get("stream_id"))
	if !ok {
		return false
	}
	resp.Body.Close()
	intercept.SetBody(resp, audio)
	resp.Header.Set("Content-Type", "audio/ogg; codecs=opus")
	return true
}
