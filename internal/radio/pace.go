package radio

import "time"

// Темп отдачи. Плеер колонки буферизует жадно (на деле ~2 минуты mp3 за
// несколько секунд), и без ограничения «дальше» переключало бы трек, которого
// ещё не слышно. Поэтому поток отдаётся со скоростью воспроизведения, не дальше
// Lead секунд вперёд от оценки того, что уже проиграно. Как Icecast: запас на
// старте, дальше в реальном времени.

// DefaultLead — на сколько секунд звука поток может опережать воспроизведение.
const DefaultLead = 5 * time.Second

// defaultRate — байт/с, если битрейт трека не распознан (mp3 320).
const defaultRate = 320000 / 8

// segment — трек в потоке: с байта start звук идёт со скоростью rate байт/с,
// at — время звука (с) на байте start от начала потока.
type segment struct {
	start int64
	at    float64
	rate  float64
	track int  // индекс в session.hist, -1 — неизвестен
	done  bool // трек дошёл до конца файла, а не оборван skip/rewind
}

// clock оценивает, сколько звука потока проиграно. Под session.mu.
type clock struct {
	segs    []segment
	played  float64 // секунд звука проиграно (оценка)
	last    time.Time
	maxSent int64 // дальше этого байта плеер ничего не получал
}

// timeAt — время звука на байте pos.
func (c *clock) timeAt(pos int64) float64 {
	for i := len(c.segs) - 1; i >= 0; i-- {
		if s := c.segs[i]; s.start <= pos {
			return s.at + float64(pos-s.start)/s.rate
		}
	}
	return float64(pos) / defaultRate
}

// addSegment — с байта start начался трек track (индекс в истории) с битрейтом rate.
func (c *clock) addSegment(start int64, rate float64, track int) {
	if rate <= 0 {
		rate = defaultRate
	}
	if len(c.segs) >= 64 { // старые позиции давно вытеснены из хвоста
		c.segs = append(c.segs[:0:0], c.segs[32:]...)
	}
	c.segs = append(c.segs, segment{start: start, at: c.timeAt(start), rate: rate, track: track})
}

// wait — сколько подождать перед отдачей байта pos. Проигранное не обгоняет
// отданное: после паузы или недогруза плеер получает запас lead, не больше.
func (c *clock) wait(pos int64, lead time.Duration, now time.Time) time.Duration {
	if !c.last.IsZero() {
		c.played += now.Sub(c.last).Seconds()
	}
	c.last = now
	if sent := c.timeAt(c.maxSent); c.played > sent {
		c.played = sent
	}
	ahead := c.timeAt(pos) - c.played - lead.Seconds()
	if ahead <= 0 {
		return 0
	}
	return time.Duration(ahead * float64(time.Second))
}

func (c *clock) sent(pos int64) { c.maxSent = max(c.maxSent, pos) }

// audible — индекс трека, который сейчас слышно (оценка played на момент now);
// -1 — ещё ничего не отдали.
func (c *clock) audible(now time.Time) int {
	if i := c.audibleSeg(now); i >= 0 {
		return c.segs[i].track
	}
	return -1
}

// audibleSeg — индекс в segs сегмента, который сейчас слышно; -1 — нет.
func (c *clock) audibleSeg(now time.Time) int {
	played := c.playedAt(now)
	for i := len(c.segs) - 1; i >= 0; i-- {
		if c.segs[i].at <= played {
			return i
		}
	}
	return -1
}

// playedAt — оценка проигранного на момент now, не дальше отданного.
func (c *clock) playedAt(now time.Time) float64 {
	played := c.played
	if !c.last.IsZero() {
		played += now.Sub(c.last).Seconds()
	}
	return min(played, c.timeAt(c.maxSent))
}

// segAt — индекс сегмента, начинающегося с байта start; -1 — вытеснен.
func (c *clock) segAt(start int64) int {
	for i := len(c.segs) - 1; i >= 0; i-- {
		if c.segs[i].start == start {
			return i
		}
	}
	return -1
}

// mp3Rate — битрейт (байт/с) по заголовкам первых mp3-кадров в b; ok=false —
// кадров не нашли. Берётся максимум: Xing/Info-кадр в начале бывает ниже.
func mp3Rate(b []byte) (float64, bool) {
	for i := 0; i+4 <= len(b); i++ {
		_, n := frameHeader(b[i:])
		if n == 0 {
			continue
		}
		// синк подтверждаем следующим кадром, иначе это случайные байты
		if i+n+4 <= len(b) {
			if _, n2 := frameHeader(b[i+n:]); n2 == 0 {
				continue
			}
		}
		best := 0
		for k, j := 0, i; k < 8 && j+4 <= len(b); k++ {
			kbps, n := frameHeader(b[j:])
			if n == 0 {
				break
			}
			best = max(best, kbps)
			j += n
		}
		return float64(best) * 1000 / 8, true
	}
	return 0, false
}

var (
	l3v1Kbps = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	l3v2Kbps = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
	v1Rates  = [4]int{44100, 48000, 32000, 0}
)

// frameHeader разбирает заголовок кадра MPEG Layer III: битрейт (кбит/с) и
// длину кадра в байтах; n=0 — не заголовок.
func frameHeader(h []byte) (kbps, n int) {
	if len(h) < 4 || h[0] != 0xFF || h[1]&0xE0 != 0xE0 {
		return 0, 0
	}
	ver := h[1] >> 3 & 3 // 3 — MPEG1, 2 — MPEG2, 0 — MPEG2.5
	layer := h[1] >> 1 & 3
	bri, sri, pad := h[2]>>4, h[2]>>2&3, int(h[2]>>1&1)
	if ver == 1 || layer != 1 || sri == 3 {
		return 0, 0
	}
	sr := v1Rates[sri]
	switch ver {
	case 2:
		sr /= 2
	case 0:
		sr /= 4
	}
	if ver == 3 {
		kbps = l3v1Kbps[bri]
		n = 144000*kbps/sr + pad
	} else {
		kbps = l3v2Kbps[bri]
		n = 72000*kbps/sr + pad
	}
	if kbps == 0 {
		return 0, 0
	}
	return kbps, n
}
