package sound

import (
	"math"
	"os"
	"testing"
	"time"
)

func TestFFTPeak(t *testing.T) {
	x := make([]complex128, N)
	for i := range x {
		x[i] = complex(math.Sin(2*math.Pi*50*float64(i)/N), 0)
	}
	fft(x)
	best := 0
	for k := 1; k < N/2; k++ {
		if math.Abs(real(x[k]))+math.Abs(imag(x[k])) > math.Abs(real(x[best]))+math.Abs(imag(x[best])) {
			best = k
		}
	}
	if best != 50 {
		t.Fatalf("peak at bin %d, want 50", best)
	}
}

func tone(a *analyzer, hz, amp float64, off int) {
	for i := range a.in {
		a.in[i] = amp * math.Sin(2*math.Pi*hz*float64(off+i)/Rate)
	}
}

func TestAnalyzerBands(t *testing.T) {
	a := newAnalyzer()
	var l Levels
	for k := range 20 {
		tone(a, 100, 0.3, k*N)
		l = a.step(time.Now())
	}
	if l.Bands[0] < 0.9 && l.Bands[1] < 0.9 {
		t.Fatalf("100 Hz must light low bands: %v", l.Bands)
	}
	if l.Bands[Bands-1] > 0.2 {
		t.Fatalf("high band lit by 100 Hz: %v", l.Bands)
	}

	b := newAnalyzer()
	for k := range 20 {
		tone(b, 0, 0, k*N)
		l = b.step(time.Now())
	}
	for _, v := range l.Bands {
		if v > 0.01 {
			t.Fatalf("silence must stay dark: %v", l.Bands)
		}
	}
}

func TestBeat(t *testing.T) {
	a := newAnalyzer()
	beats := 0
	for k := range 200 {
		amp := 0.01
		if k%20 == 0 { // удар каждые ~0.4 с
			amp = 0.5
		}
		tone(a, 80, amp, k*N)
		l := a.step(time.Now())
		beats = l.Beats
	}
	if beats < 8 {
		t.Fatalf("beats %d, want ~10", beats)
	}
}

// Фейковый parec бесконечно льёт нули; захват должен его убить после linger.
func TestCaptureStops(t *testing.T) {
	if testing.Short() {
		t.Skip("ждёт linger")
	}
	dir := t.TempDir()
	bin := dir + "/parec"
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec cat /dev/zero\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Capture{Device: "x", Bin: bin}
	c.Want()
	time.Sleep(300 * time.Millisecond)
	if !c.Running() {
		t.Fatal("not running after Want")
	}
	deadline := time.Now().Add(linger + 2*time.Second)
	for c.Running() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if c.Running() {
		t.Fatal("capture still running after linger")
	}
}

// Сжатая музыка: громкость гуляет всего на ~3 дБ, шкала всё равно должна ходить
// от низа до верха, а не стоять у пика.
func TestVUCompressed(t *testing.T) {
	a := newAnalyzer()
	lo, hi := 1.0, 0.0
	for k := range 400 {
		amp := 0.3 * (0.85 + 0.15*math.Sin(2*math.Pi*float64(k)/12)) // ~0.25 с период
		tone(a, 200, amp, k*N)
		l := a.step(time.Now())
		if k > 100 {
			lo, hi = math.Min(lo, l.Level), math.Max(hi, l.Level)
		}
	}
	if lo > 0.3 || hi < 0.9 {
		t.Fatalf("level range %.2f..%.2f, want ~0..1", lo, hi)
	}
}
