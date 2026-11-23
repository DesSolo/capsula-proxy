package radio

import (
	"log"
	"time"

	"capsula-proxy/internal/music"
)

// Обратная связь по волне: когда слышимый трек сменился (по часам pacing),
// прошлому уходит trackFinished (дошёл до конца файла) или skip (оборван
// «дальше»/«назад»/новым потоком), новому — trackStarted. Перед первым треком
// потока — radioStarted. Шлётся только для треков с Batch (волна), в фоне:
// ошибка API — строка в логе, звук не ждёт.

// trackPlayLocked замечает смену слышимого сегмента. Под s.mu.
func (s *session) trackPlayLocked(now time.Time) {
	i := s.clk.audibleSeg(now)
	if i < 0 {
		return
	}
	seg := s.clk.segs[i]
	if s.playing && seg.start == s.playStart || seg.start < s.origin {
		return // тот же трек; или до перехода (jump), а новый ещё не начался
	}
	if s.playing {
		s.finishLocked(seg.at)
	}
	s.playing, s.playStart = true, seg.start
	t, ok := s.histAt(seg.track)
	if !ok || t.Batch == "" {
		return
	}
	if !s.radioStarted {
		s.radioStarted = true
		s.report(music.PlayEvent{Type: music.RadioStarted, Batch: t.Batch}, "")
	}
	s.report(music.PlayEvent{Type: music.TrackStarted, TrackID: t.ID, Batch: t.Batch}, "")
}

// finishLocked закрывает слышимый сегмент: звучал до времени end. Под s.mu.
func (s *session) finishLocked(end float64) {
	s.playing = false
	j := s.clk.segAt(s.playStart)
	if j < 0 {
		return
	}
	seg := s.clk.segs[j]
	t, ok := s.histAt(seg.track)
	if !ok || t.Batch == "" {
		return
	}
	typ := music.TrackSkipped
	if seg.done {
		typ = music.TrackFinished
	}
	s.report(music.PlayEvent{Type: typ, TrackID: t.ID, Batch: t.Batch, Played: max(end-seg.at, 0)}, t.Title)
}

// markDone: трек src дочитан до конца файла, а не оборван.
func (s *session) markDone() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.clk.segs); n > 0 && s.srcGen == s.gen && !s.srcFresh && s.clk.segs[n-1].track == s.srcTrack {
		s.clk.segs[n-1].done = true
	}
}

func (s *session) histAt(i int) (music.Track, bool) {
	if i < 0 || i >= len(s.hist) {
		return music.Track{}, false
	}
	return s.hist[i], true
}

// report шлёт событие в фоне; title непуст — успех тоже в лог.
func (s *session) report(ev music.PlayEvent, title string) {
	if s.rep == nil {
		return
	}
	rep := s.rep
	go func() {
		if err := rep.Report(ev); err != nil {
			log.Printf("[radio] волна %s %s: %v", ev.Type, ev.TrackID, err)
			return
		}
		if title != "" {
			log.Printf(">>> radio: волна %s %q (%.0f с)", ev.Type, title, ev.Played)
		}
	}()
}
