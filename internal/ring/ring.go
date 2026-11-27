// Package ring — эффекты LED-кольца колонки. Кадры считаются здесь и шлются
// в lapi /rgb_control с частотой FPS, те же кадры раздаются подписчикам (превью в админке).
package ring

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"capsula-proxy/internal/sound"
)

// FPS — частота кадров анимации. /rgb_control отвечает за ~5-10 мс, запас большой.
const FPS = 20

// DefaultLeds — диодов в кольце: IS31FL3236, 36 каналов = 12 RGB.
const DefaultLeds = 12

// ErrInvalid — кривое состояние (цвет, эффект); остальные ошибки Set — от колонки.
var ErrInvalid = errors.New("ring")

// Effects — эффекты в порядке показа в админке.
var Effects = []string{"static", "gradient", "spin", "breathe", "fade", "wave", "comet", "rainbow", "off"}

// MusicEffects — светомузыка: кадр строится по звуку (Animator.Audio).
var MusicEffects = []string{"spectrum", "vu", "beat"}

// Когда светомузыка перекрывает эффект кольца.
const (
	MusicOff    = "off"
	MusicStream = "stream" // пока играет наш поток, любой провайдер (Animator.Playing)
	MusicAlways = "always" // всегда, под любой звук колонки
)

var MusicModes = []string{MusicOff, MusicStream, MusicAlways}

// defaultMusicPalette — если ни у светомузыки, ни у кольца нет цветов.
var defaultMusicPalette = []Color{{0xff, 0x00, 0x40}, {0xff, 0xa0, 0x00}, {0x00, 0xff, 0xc0}}

func isMusic(e string) bool { return slices.Contains(MusicEffects, e) }

// State — что сейчас горит на кольце.
type State struct {
	Effect     string   `json:"effect"`
	Colors     []string `json:"colors"`     // палитра RRGGBB
	Speed      float64  `json:"speed"`      // множитель скорости, 1 — базовая
	Brightness int      `json:"brightness"` // 1..100, %
	// Светомузыка — отдельно от эффекта кольца: когда включается (MusicModes),
	// каким эффектом (MusicEffects) и своей палитрой (пусто — палитра кольца).
	MusicOn     string   `json:"music_on"`
	Music       string   `json:"music"`
	MusicColors []string `json:"music_colors"`
	DelayMs     int      `json:"delay_ms"` // свет позже анализа на столько: звук ещё в буфере синка
	// Top — свой цвет верхнего диода (отдельный, на крышке; RRGGBB, 000000 —
	// выключен); "" — повторяет диод 0 кольца.
	Top string `json:"top"`
}

type Color struct{ R, G, B uint8 }

func ParseHex(s string) (Color, error) {
	s = strings.TrimPrefix(s, "#")
	var c Color
	if len(s) != 6 {
		return c, fmt.Errorf("%w: цвет %q: нужно RRGGBB", ErrInvalid, s)
	}
	if _, err := fmt.Sscanf(s, "%02x%02x%02x", &c.R, &c.G, &c.B); err != nil {
		return c, fmt.Errorf("%w: цвет %q: нужно RRGGBB", ErrInvalid, s)
	}
	return c, nil
}

func (c Color) Hex() string { return fmt.Sprintf("%02x%02x%02x", c.R, c.G, c.B) }

func (c Color) scale(k float64) Color {
	f := func(v uint8) uint8 { return uint8(math.Round(float64(v) * clamp(k, 0, 1))) }
	return Color{f(c.R), f(c.G), f(c.B)}
}

func mix(a, b Color, k float64) Color {
	f := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + (float64(y)-float64(x))*k)) }
	return Color{f(a.R, b.R), f(a.G, b.G), f(a.B, b.B)}
}

// normalize дополняет пустые поля из prev и проверяет остальное.
func normalize(s, prev State) (State, []Color, error) {
	if s.Effect == "" {
		s.Effect = "static"
	}
	if isMusic(s.Effect) { // старый формат: светомузыка была эффектом кольца
		s.Music, s.MusicOn, s.Effect = s.Effect, MusicAlways, "off"
	}
	known := false
	for _, e := range Effects {
		known = known || e == s.Effect
	}
	if !known {
		return s, nil, fmt.Errorf("%w: эффект %q: есть %s", ErrInvalid, s.Effect, strings.Join(Effects, ", "))
	}
	switch s.MusicOn {
	case "": // старый формат: music задавал режим «под поток»
		s.MusicOn = MusicOff
		if s.Music != "" {
			s.MusicOn = MusicStream
		}
	case "mts": // старое имя режима
		s.MusicOn = MusicStream
	}
	if !slices.Contains(MusicModes, s.MusicOn) {
		return s, nil, fmt.Errorf("%w: режим светомузыки %q: есть %s", ErrInvalid, s.MusicOn, strings.Join(MusicModes, ", "))
	}
	if s.Music == "" {
		s.Music = MusicEffects[0]
	}
	if !isMusic(s.Music) {
		return s, nil, fmt.Errorf("%w: светомузыка %q: есть %s", ErrInvalid, s.Music, strings.Join(MusicEffects, ", "))
	}
	for i, h := range s.MusicColors {
		c, err := ParseHex(h)
		if err != nil {
			return s, nil, err
		}
		s.MusicColors[i] = c.Hex()
	}
	s.DelayMs = int(clamp(float64(s.DelayMs), 0, 3000))
	if s.Top != "" {
		c, err := ParseHex(s.Top)
		if err != nil {
			return s, nil, err
		}
		s.Top = c.Hex()
	}
	if s.Speed <= 0 {
		s.Speed = orDefault(prev.Speed, 1)
	}
	s.Speed = clamp(s.Speed, 0.1, 10)
	if s.Brightness <= 0 {
		s.Brightness = int(orDefault(float64(prev.Brightness), 100))
	}
	s.Brightness = int(clamp(float64(s.Brightness), 1, 100))

	pal := make([]Color, 0, len(s.Colors))
	for i, h := range s.Colors {
		c, err := ParseHex(h)
		if err != nil {
			return s, nil, err
		}
		pal = append(pal, c)
		s.Colors[i] = c.Hex()
	}
	if len(pal) == 0 && s.Effect != "rainbow" {
		s.Effect = "off"
	}
	return s, pal, nil
}

// Animated — меняется ли кадр со временем (светомузыка — тоже).
func Animated(effect string) bool {
	switch effect {
	case "static", "gradient", "off":
		return false
	}
	return true
}

// Frame — кадр эффекта. phase — «секунды при скорости 1»: накапливается
// аниматором, поэтому смена скорости не дёргает картинку. lv — звук для светомузыки.
func Frame(s State, pal []Color, phase float64, lv sound.Levels) []Color {
	n := DefaultLeds
	out := make([]Color, n)
	at := func(i int) Color { return pal[i%len(pal)] }
	// smooth — палитра, растянутая по кругу с плавными переходами; x в оборотах.
	smooth := func(x float64) Color {
		x = frac(x) * float64(len(pal))
		i := int(x)
		return mix(at(i), at(i+1), x-float64(i))
	}
	switch s.Effect {
	case "off":
	case "static":
		for i := range out {
			out[i] = at(i)
		}
	case "gradient":
		for i := range out {
			out[i] = smooth(float64(i) / float64(n))
		}
	case "spin": // градиент, оборот за 4 с
		for i := range out {
			out[i] = smooth(float64(i)/float64(n) - phase/4)
		}
	case "breathe": // вдох-выдох 4 с, каждый вдох — следующий цвет палитры
		cyc := phase / 4
		k := 0.04 + 0.96*(1-math.Cos(2*math.Pi*frac(cyc)))/2
		c := at(int(cyc)).scale(k)
		for i := range out {
			out[i] = c
		}
	case "fade": // всё кольцо плавно перетекает по палитре, 3 с на цвет
		c := smooth(phase / 3 / float64(len(pal)))
		for i := range out {
			out[i] = c
		}
	case "wave": // палитра узором, по нему бежит волна яркости
		for i := range out {
			x := float64(i)/float64(n) - phase/3
			k := 0.08 + 0.92*math.Pow((1+math.Cos(2*math.Pi*2*x))/2, 2)
			out[i] = smooth(float64(i) / float64(n)).scale(k)
		}
	case "comet": // голова с хвостом в треть кольца, оборот 2 с, цвет меняется на круге
		lap := phase / 2
		head := frac(lap) * float64(n)
		c := at(int(lap))
		tail := math.Max(float64(n)/3, 2)
		for i := range out {
			d := head - float64(i)
			if d < 0 {
				d += float64(n)
			}
			if d < tail {
				out[i] = c.scale(math.Pow(1-d/tail, 2))
			}
		}
	case "rainbow": // радуга по кругу, оборот 5 с
		for i := range out {
			out[i] = hue(float64(i)/float64(n) + phase/5)
		}
	case "spectrum": // зеркально от диода 0: бас, дальше по кругу — высокие
		for i := range out {
			d := mirror(i, n)
			out[i] = smooth(d * 0.999).scale(math.Pow(band(lv, d), 1.4))
		}
	case "vu": // уровень заливает кольцо от диода 0 в обе стороны
		fill := lv.Level * (float64(n)/2 + 1)
		for i := range out {
			pos := math.Min(float64(i), float64(n-i)) + 1
			out[i] = smooth(mirror(i, n) * 0.999).scale(clamp(fill-pos+1, 0, 1))
		}
	case "beat": // вспышка на удар, каждый удар — сдвиг палитры, градиент медленно крутится
		k := math.Max(0.1+0.9*lv.Beat, 0.5*lv.Level)
		shift := float64(lv.Beats) / float64(len(pal))
		for i := range out {
			out[i] = smooth(float64(i)/float64(n) - phase/20 + shift).scale(k)
		}
	}
	k := float64(s.Brightness) / 100
	for i := range out {
		out[i] = out[i].scale(k)
	}
	return out
}

// Audio — источник звука для светомузыки (sound.Capture).
type Audio interface {
	Want()
	At(delay time.Duration) sound.Levels
}

// Animator крутит текущий эффект и шлёт кадры в send.
type Animator struct {
	send func([]string) error

	// Задаются до первого Set. Audio == nil — светомузыки нет;
	// Playing == nil — режим Music не включается никогда.
	Audio   Audio
	Playing func() bool
	// StatePath — куда сохранять состояние (Restore поднимает его после ребута).
	StatePath string
	// Readback — что реально горит (sysfs). Агент перетирает статичный кадр своей
	// индикацией и не возвращает: по нему видно, когда пора вернуть. nil — повтор вслепую.
	Readback func() ([]string, error)
	guard    timings

	setMu sync.Mutex // сериализует Set: старый цикл должен встать до нового
	mu    sync.Mutex
	st    State
	last  []string
	phase float64
	subs  map[chan []string]struct{}
	stop  chan struct{}
	done  chan struct{}
}

// New: send получает кадр как список RRGGBB по диодам.
func New(send func([]string) error) *Animator {
	return &Animator{
		send:  send,
		st:    State{Effect: "off", Speed: 1, Brightness: 100},
		guard: defaultGuard,
		subs:  map[chan []string]struct{}{},
	}
}

// Set меняет эффект. Первый кадр шлётся синхронно: его ошибка (колонка/lapi
// недоступны) возвращается сразу. Анимация продолжается в фоне.
func (a *Animator) Set(s State) (State, error) {
	a.setMu.Lock()
	defer a.setMu.Unlock()

	a.mu.Lock()
	prev := a.st
	a.mu.Unlock()
	s, pal, err := normalize(s, prev)
	if err != nil {
		return prev, err
	}
	if a.Audio == nil && s.MusicOn != MusicOff {
		return prev, fmt.Errorf("%w: светомузыка недоступна", ErrInvalid)
	}
	p := palettes{ring: pal, music: musicPalette(s, pal)}

	if a.stop != nil {
		close(a.stop)
		<-a.done
		a.stop, a.done = nil, nil
	}

	a.mu.Lock()
	a.st = s
	phase := a.phase
	a.mu.Unlock()

	a.save(s)
	err = a.emit(a.frame(s, p, phase))
	// Цикл крутится и для статики: сторожит кольцо от перерисовки агентом.
	a.stop, a.done = make(chan struct{}), make(chan struct{})
	go a.loop(s, p, a.stop, a.done)
	return s, err
}

// palettes — палитры кольца и светомузыки, разобранные один раз в Set.
type palettes struct{ ring, music []Color }

// musicPalette — своя палитра светомузыки, иначе кольца, иначе по умолчанию.
func musicPalette(s State, ring []Color) []Color {
	var out []Color
	for _, h := range s.MusicColors {
		c, _ := ParseHex(h) // проверены в normalize
		out = append(out, c)
	}
	switch {
	case len(out) > 0:
		return out
	case len(ring) > 0:
		return ring
	}
	return defaultMusicPalette
}

// Effective — эффект, который сейчас рисуется: светомузыка, если её режим
// сейчас активен, иначе эффект кольца.
func (a *Animator) Effective(s State) string {
	switch s.MusicOn {
	case MusicAlways:
		return s.Music
	case MusicStream:
		if a.Playing != nil && a.Playing() {
			return s.Music
		}
	}
	return s.Effect
}

// Active — что горит прямо сейчас (для админки).
func (a *Animator) Active() string { return a.Effective(a.State()) }

func (a *Animator) frame(s State, p palettes, phase float64) []Color {
	s.Effect = a.Effective(s)
	pal := p.ring
	var lv sound.Levels
	if isMusic(s.Effect) {
		pal = p.music
		a.Audio.Want()
		lv = a.Audio.At(time.Duration(s.DelayMs) * time.Millisecond)
	}
	return withTop(Frame(s, pal, phase, lv), s)
}

// HwLeds — диодов в кадре колонки: 12 кольца и верхний (AW2013) последним.
const HwLeds = DefaultLeds + 1

// withTop приводит кадр к железу: 12 диодов кольца и верхний — свой цвет
// или цвет диода 0.
func withTop(ring []Color, s State) []Color {
	out := make([]Color, HwLeds)
	if len(ring) == 0 {
		return out
	}
	for i := range DefaultLeds {
		out[i] = ring[i%len(ring)]
	}
	out[DefaultLeds] = out[0]
	if s.Top != "" {
		c, _ := ParseHex(s.Top) // проверен в normalize
		out[DefaultLeds] = c.scale(float64(s.Brightness) / 100)
	}
	return out
}

// Restore поднимает сохранённое состояние; файла нет — ничего не делает.
func (a *Animator) Restore() error {
	if a.StatePath == "" {
		return nil
	}
	b, err := os.ReadFile(a.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("%s: %w", a.StatePath, err)
	}
	_, err = a.Set(s)
	return err
}

func (a *Animator) save(s State) {
	if a.StatePath == "" {
		return
	}
	b, _ := json.Marshal(s)
	tmp := a.StatePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		log.Printf("ring: сохранить состояние: %v", err)
		return
	}
	if err := os.Rename(tmp, a.StatePath); err != nil {
		log.Printf("ring: сохранить состояние: %v", err)
	}
}

func (a *Animator) State() State {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.st
	st.Colors = append([]string(nil), st.Colors...)
	return st
}

// Last — последний отправленный кадр.
func (a *Animator) Last() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last
}

// Subscribe раздаёт кадры. Медленный подписчик теряет промежуточные кадры.
func (a *Animator) Subscribe() (<-chan []string, func()) {
	ch := make(chan []string, 1)
	a.mu.Lock()
	a.subs[ch] = struct{}{}
	a.mu.Unlock()
	return ch, func() {
		a.mu.Lock()
		delete(a.subs, ch)
		a.mu.Unlock()
	}
}

// timings сторожа статики: как часто смотреть на кольцо, сколько картинке агента
// стоять неизменной до возврата нашей, как часто повторять кадр без Readback.
type timings struct{ every, stable, blind time.Duration }

var defaultGuard = timings{500 * time.Millisecond, 1500 * time.Millisecond, 2 * time.Second}

func (a *Animator) loop(s State, p palettes, stop, done chan struct{}) {
	defer close(done)
	t := time.NewTicker(time.Second / FPS)
	defer t.Stop()
	prev := time.Now()
	fails := 0
	g := guard{a: a, t: a.guard}
	for {
		select {
		case <-stop:
			return
		case now := <-t.C:
			a.mu.Lock()
			a.phase += now.Sub(prev).Seconds() * s.Speed
			phase := a.phase
			a.mu.Unlock()
			prev = now
			eff := a.Effective(s)
			err := a.emit(a.frame(s, p, phase))
			if err == nil && !Animated(eff) && !isMusic(eff) {
				err = g.check(now)
			} else {
				g = guard{a: a, t: a.guard}
			}
			if err != nil {
				if fails%(FPS*30) == 0 { // не чаще раза в 30 с
					log.Printf("ring: %v", err)
				}
				fails++
			} else {
				fails = 0
			}
		}
	}
}

// guard возвращает статичный кадр после чужой индикации на кольце.
type guard struct {
	a      *Animator
	t      timings
	next   time.Time // следующая проверка
	forced time.Time // последний слепой повтор
	seen   []string  // чужая картинка
	since  time.Time // с каких пор она не меняется
}

func (g *guard) check(now time.Time) error {
	if now.Before(g.next) {
		return nil
	}
	g.next = now.Add(g.t.every)
	last := g.a.Last()
	var cur []string
	var err error
	if g.a.Readback != nil {
		cur, err = g.a.Readback()
	}
	if g.a.Readback == nil || err != nil {
		if g.forced.IsZero() {
			g.forced = now
		}
		if now.Sub(g.forced) < g.t.blind {
			return nil
		}
		g.forced = now
		return g.a.resend(last)
	}
	if matches(cur, last) {
		g.seen = nil
		return nil
	}
	if !slices.Equal(cur, g.seen) {
		g.seen, g.since = cur, now
		return nil
	}
	if now.Sub(g.since) < g.t.stable {
		return nil
	}
	g.seen = nil
	log.Printf("ring: кольцо перерисовано (%s…), возвращаю кадр", cur[0])
	return g.a.resend(last)
}

// matches — совпадает ли то, что горит, с нашим кадром (±2 на канал: округления).
func matches(cur, want []string) bool {
	n := min(len(cur), len(want))
	if n == 0 {
		return len(want) == 0
	}
	for i := range n {
		a, errA := ParseHex(cur[i])
		b, errB := ParseHex(want[i])
		if errA != nil || errB != nil {
			return false
		}
		d := func(x, y uint8) bool { return int(x)-int(y) > 2 || int(y)-int(x) > 2 }
		if d(a.R, b.R) || d(a.G, b.G) || d(a.B, b.B) {
			return false
		}
	}
	return true
}

// resend возвращает кадр. voice-agent пишет в чип только каналы, изменившиеся
// относительно его кэша, а кэш может разойтись с железом: сначала кадр со сдвигом
// каждого канала на 1 (глазу не видно), чтобы агент переписал всё.
func (a *Animator) resend(hex []string) error {
	if hex == nil {
		return nil
	}
	nudged := make([]string, len(hex))
	for i, h := range hex {
		c, err := ParseHex(h)
		if err != nil {
			return err
		}
		nudged[i] = Color{c.R ^ 1, c.G ^ 1, c.B ^ 1}.Hex()
	}
	if err := a.send(nudged); err != nil {
		return err
	}
	return a.send(hex)
}

// emit шлёт кадр, если он отличается от предыдущего, и раздаёт подписчикам.
func (a *Animator) emit(frame []Color) error {
	hex := make([]string, len(frame))
	for i, c := range frame {
		hex[i] = c.Hex()
	}
	a.mu.Lock()
	same := slices.Equal(hex, a.last)
	a.mu.Unlock()
	if same {
		return nil
	}
	if err := a.send(hex); err != nil {
		return err
	}
	a.mu.Lock()
	a.last = hex
	for ch := range a.subs {
		select {
		case <-ch:
		default:
		}
		ch <- hex
	}
	a.mu.Unlock()
	return nil
}

// mirror — положение диода в половине кольца: 0 у диода 0, 1 напротив.
func mirror(i, n int) float64 {
	if n < 2 {
		return 0
	}
	return math.Min(float64(i), float64(n-i)) / (float64(n) / 2)
}

// band — уровень полосы в точке d∈[0,1] с интерполяцией между полосами.
func band(lv sound.Levels, d float64) float64 {
	x := d * (sound.Bands - 1)
	i := min(int(x), sound.Bands-2)
	return lv.Bands[i] + (lv.Bands[i+1]-lv.Bands[i])*(x-float64(i))
}

func hue(h float64) Color {
	h = frac(h) * 6
	x := 1 - math.Abs(math.Mod(h, 2)-1)
	var r, g, b float64
	switch int(h) {
	case 0:
		r, g = 1, x
	case 1:
		r, g = x, 1
	case 2:
		g, b = 1, x
	case 3:
		g, b = x, 1
	case 4:
		r, b = x, 1
	default:
		r, b = 1, x
	}
	return Color{uint8(r * 255), uint8(g * 255), uint8(b * 255)}
}

func frac(x float64) float64 { return x - math.Floor(x) }

func clamp(x, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, x)) }

func orDefault(v, def float64) float64 {
	if v > 0 {
		return v
	}
	return def
}
