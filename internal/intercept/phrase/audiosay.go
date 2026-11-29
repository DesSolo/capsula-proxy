package phrase

import (
	"log"
	"strings"
)

// AudioSay: если asr_text совпал с правилом, запоминает stream_id ответа в
// сторе (→ StreamStore подменит звук на /stream). Команды ответа не меняет —
// колонка сама запросит /stream по тому же stream_id.
type AudioSay struct {
	audio map[string][]byte // lower(match) -> ogg/opus
	store *StreamStore
}

func NewAudioSay(rules map[string][]byte, store *StreamStore) *AudioSay {
	norm := make(map[string][]byte, len(rules))
	for k, v := range rules {
		norm[strings.ToLower(k)] = v
	}
	return &AudioSay{audio: norm, store: store}
}

func (*AudioSay) Name() string { return "audiosay" }

func (h *AudioSay) Handle(p *Phrase) ([]any, bool) {
	asr := strings.ToLower(p.ASR)
	for match, audio := range h.audio {
		if !strings.Contains(asr, match) {
			continue
		}
		sids := p.TTSStreamIDs()
		if len(sids) == 0 {
			log.Printf(">>> audiosay %q: нет tts.stream_id в ответе, пропускаю", p.ASR)
			return nil, false
		}
		for _, sid := range sids {
			h.store.Put(sid, audio)
		}
		log.Printf(">>> audiosay %q -> свой звук (%d B) на stream_id %v", p.ASR, len(audio), sids)
		return p.Commands(), true // команды не трогаем, звук подменим на /stream
	}
	return nil, false
}
