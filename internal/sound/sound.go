// Package sound — анализ того, что играет колонка: parec с monitor-источника
// PulseAudio -> FFT -> уровни полос и бит. Нужен светомузыке кольца.
// parec держится, только пока кто-то зовёт Want; без запросов гасится.
package sound

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"log"
	"math"
	"math/cmplx"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	Rate  = 48000
	N     = 1024 // окно FFT, ~21 мс
	Bands = 12

	linger  = 3 * time.Second // parec живёт после последнего Want
	history = 3 * time.Second // сколько хранить снимков для задержки
	floor   = 1e-4            // ниже — тишина (≈ -80 dBFS), AGC не тянет шум
)

// Levels — снимок звука, всё в 0..1.
type Levels struct {
	At    time.Time
	Bands [Bands]float64 // от низких к высоким
	Level float64        // общая громкость
	Beat  float64        // 1 в момент удара, затем затухает
	Beats int            // счётчик ударов — эффектам для смены цвета
}

// Capture — источник уровней. Нулевое значение не годится, нужен New.
type Capture struct {
	Device string // monitor-источник, напр. master.monitor
	Bin    string // путь к parec; пусто — из PATH

	mu      sync.Mutex
	want    time.Time
	running bool
	hist    []Levels
}

func New(device string) *Capture { return &Capture{Device: device} }

// Want продлевает захват; первый вызов запускает parec.
func (c *Capture) Want() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.want = time.Now()
	if !c.running {
		c.running = true
		go c.run()
	}
}

// At — уровни на момент now-delay (свет догоняет звук, ушедший в буфер синка).
// Нет данных — нули.
func (c *Capture) At(delay time.Duration) Levels {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := time.Now().Add(-delay)
	for i := len(c.hist) - 1; i >= 0; i-- {
		if !c.hist[i].At.After(t) {
			return c.hist[i]
		}
	}
	if len(c.hist) > 0 {
		return c.hist[0]
	}
	return Levels{}
}

func (c *Capture) bin() string {
	if c.Bin != "" {
		return c.Bin
	}
	return "parec"
}

// Running — жив ли захват.
func (c *Capture) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

func (c *Capture) idle() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.want) < linger {
		return false
	}
	c.running = false
	c.hist = nil
	return true
}

func (c *Capture) push(l Levels) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hist = append(c.hist, l)
	cut := 0
	for cut < len(c.hist) && time.Since(c.hist[cut].At) > history {
		cut++
	}
	c.hist = c.hist[cut:]
}

func (c *Capture) run() {
	for {
		err := c.capture()
		if c.idle() {
			return
		}
		log.Printf("sound: parec: %v; перезапуск через 2 с", err)
		time.Sleep(2 * time.Second)
		if c.idle() {
			return
		}
	}
}

// capture крутит один parec, пока Want не перестанут звать.
func (c *Capture) capture() error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin(), "-d", c.Device, "--raw",
		"--format=float32le", "--channels=2", "--rate="+strconv.Itoa(Rate), "--latency-msec=40")
	// Прокси убили или он упал — parec умирает следом, а не висит сиротой у init.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Сначала убить, потом ждать: parec сам не выходит.
	defer func() { cancel(); cmd.Wait() }()

	r := bufio.NewReaderSize(out, N*8*2)
	buf := make([]byte, N*8) // N стерео-сэмплов float32
	a := newAnalyzer()
	for {
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
		for i := range N {
			l := math.Float32frombits(binary.LittleEndian.Uint32(buf[i*8:]))
			rr := math.Float32frombits(binary.LittleEndian.Uint32(buf[i*8+4:]))
			a.in[i] = float64(l+rr) / 2
		}
		c.push(a.step(time.Now()))
		c.mu.Lock()
		stop := time.Since(c.want) >= linger
		c.mu.Unlock()
		if stop {
			return nil
		}
	}
}

// analyzer — состояние между окнами: AGC, сглаживание, детектор бита.
type analyzer struct {
	in     []float64
	win    []float64
	edges  [Bands + 1]int // границы полос в бинах FFT
	peak   [Bands]float64 // AGC: медленно спадающий максимум полосы
	smooth [Bands]float64
	dbAvg  float64 // средняя громкость, дБ
	dbDev  float64 // средний разброс громкости вокруг неё, дБ
	level  float64
	bassAv float64 // скользящее среднее баса для бита
	beat   float64
	beats  int
	since  int // окон с прошлого удара
}

func newAnalyzer() *analyzer {
	a := &analyzer{in: make([]float64, N), win: make([]float64, N)}
	for i := range a.win {
		a.win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(N-1)) // Ханн
	}
	lo, hi := 60.0, 10000.0
	prev := 0
	for b := 0; b <= Bands; b++ {
		f := lo * math.Pow(hi/lo, float64(b)/Bands)
		bin := max(int(math.Round(f*N/Rate)), prev+1)
		a.edges[b] = bin
		prev = bin
	}
	return a
}

func (a *analyzer) step(now time.Time) Levels {
	x := make([]complex128, N)
	rms := 0.0
	for i, v := range a.in {
		x[i] = complex(v*a.win[i], 0)
		rms += v * v
	}
	rms = math.Sqrt(rms / N)
	fft(x)

	var bands [Bands]float64
	for b := range Bands {
		s := 0.0
		for k := a.edges[b]; k < a.edges[b+1]; k++ {
			s += cmplx.Abs(x[k])
		}
		bands[b] = s / float64(a.edges[b+1]-a.edges[b])
	}

	l := Levels{At: now}
	for b, v := range bands {
		// AGC: максимум полосы спадает ~за 10 с, но не ниже шумового порога.
		a.peak[b] = math.Max(v, math.Max(a.peak[b]*0.995, floor*N/4))
		n := v / a.peak[b]
		// Быстрая атака, плавный спад — без мерцания.
		a.smooth[b] = math.Max(n, a.smooth[b]*0.82)
		l.Bands[b] = a.smooth[b]
	}
	a.level = math.Max(a.vu(rms), a.level*0.85)
	l.Level = a.level

	// Бит: бас (две нижние полосы) резко выше своего среднего, не чаще ~4 Гц.
	bass := (bands[0] + bands[1]) / 2
	a.since++
	if a.bassAv > 0 && bass > a.bassAv*1.5 && bass > floor*N && a.since > 10 {
		a.beat, a.beats, a.since = 1, a.beats+1, 0
	} else {
		a.beat *= 0.85
	}
	a.bassAv = a.bassAv*0.95 + bass*0.05
	l.Beat, l.Beats = a.beat, a.beats
	return l
}

// Шкала громкости. У сжатой музыки RMS окна почти всегда в паре дБ от пика,
// и уровень «громкость/пик» стоит у верха шкалы. Поэтому уровень меряется от
// средней громкости последней секунды в её же разбросах: среднее — около середины,
// края — ±vuSigmas отклонений.
const (
	vuAlpha  = 0.03 // вес окна в среднем: ~1 с памяти
	vuSigmas = 1.5
	vuMid    = 0.4 // среднее чуть ниже середины: пиковое удержание тянет вверх
	vuMinDev = 1.0 // дБ: ровный звук не раздувается в мигание на всю шкалу
)

func (a *analyzer) vu(rms float64) float64 {
	if rms < floor {
		return 0 // тишину не учитываем, чтобы шкала не съехала за паузу
	}
	db := 20 * math.Log10(rms)
	if a.dbDev == 0 {
		a.dbAvg, a.dbDev = db, vuMinDev*2
	}
	a.dbAvg += vuAlpha * (db - a.dbAvg)
	a.dbDev += vuAlpha * (math.Abs(db-a.dbAvg) - a.dbDev)
	dev := math.Max(a.dbDev, vuMinDev)
	return clamp01(vuMid + (db-a.dbAvg)/(2*vuSigmas*dev))
}

func clamp01(x float64) float64 { return math.Max(0, math.Min(1, x)) }

// fft — радикс-2 на месте, len(x) — степень двойки.
func fft(x []complex128) {
	n := len(x)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		w := cmplx.Exp(complex(0, -2*math.Pi/float64(size)))
		for start := 0; start < n; start += size {
			wk := complex(1, 0)
			for k := range size / 2 {
				u, v := x[start+k], x[start+k+size/2]*wk
				x[start+k], x[start+k+size/2] = u+v, u-v
				wk *= w
			}
		}
	}
}
