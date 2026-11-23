package radio

import (
	"bytes"
	"testing"
	"time"
)

// mp3Frames — n кадров MPEG1 Layer III, 44.1 кГц, kbps-индекс bri.
func mp3Frames(bri byte, n int) []byte {
	kbps := l3v1Kbps[bri]
	size := 144000 * kbps / 44100
	var out []byte
	for range n {
		f := make([]byte, size)
		f[0], f[1], f[2] = 0xFF, 0xFB, bri<<4
		out = append(out, f...)
	}
	return out
}

func TestMP3Rate(t *testing.T) {
	cases := map[string]struct {
		in   []byte
		want float64
		ok   bool
	}{
		"320":            {mp3Frames(14, 5), 40000, true},
		"128":            {mp3Frames(9, 5), 16000, true},
		"мусор перед":    {append([]byte{0xFF, 0xFB, 0x00, 1, 2, 3}, mp3Frames(14, 3)...), 40000, true},
		"Xing 128 + 320": {append(mp3Frames(9, 1), mp3Frames(14, 4)...), 40000, true},
		"не mp3":         {bytes.Repeat([]byte("x"), 5000), 0, false},
	}
	for name, c := range cases {
		got, ok := mp3Rate(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: %v %v, ждали %v %v", name, got, ok, c.want, c.ok)
		}
	}
}

func TestClockPacing(t *testing.T) {
	var c clock
	c.addSegment(0, 40000, 0)
	lead := 5 * time.Second
	t0 := time.Unix(1000, 0)

	if d := c.wait(0, lead, t0); d != 0 {
		t.Fatalf("старт: ждать %v", d)
	}
	c.sent(200000) // 5 с звука — ровно запас
	if d := c.wait(200000, lead, t0); d != 0 {
		t.Fatalf("в пределах запаса: %v", d)
	}
	if d := c.wait(240000, lead, t0); d != time.Second {
		t.Fatalf("на 1 с сверх запаса: %v", d)
	}
	c.sent(240000)
	if d := c.wait(240000, lead, t0.Add(time.Second)); d != 0 {
		t.Fatalf("через 1 с: %v", d)
	}
	// пауза минуту: проигранное не обгоняет отданное, запас снова lead, не больше
	t1 := t0.Add(61 * time.Second)
	if d := c.wait(240000+200000, lead, t1); d != 0 {
		t.Fatalf("после паузы запас: %v", d)
	}
	if d := c.wait(240000+240000, lead, t1); d != time.Second {
		t.Fatalf("после паузы сверх запаса: %v", d)
	}
}

func TestClockSegments(t *testing.T) {
	var c clock
	c.addSegment(0, 40000, 0)      // 320: 400000 байт = 10 с
	c.addSegment(400000, 16000, 1) // 128
	if got := c.timeAt(400000 + 32000); got != 12 {
		t.Fatalf("timeAt = %v, ждали 12", got)
	}
}
