package ring

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"capsula-proxy/internal/sound"
)

func TestNormalize(t *testing.T) {
	prev := State{Speed: 2, Brightness: 50}
	s, pal, err := normalize(State{Colors: []string{"#FF0000", "00ff00"}}, prev)
	if err != nil {
		t.Fatal(err)
	}
	if s.Effect != "static" || s.Speed != 2 || s.Brightness != 50 {
		t.Fatalf("defaults from prev: %+v", s)
	}
	if len(pal) != 2 || s.Colors[0] != "ff0000" {
		t.Fatalf("palette: %+v %v", s.Colors, pal)
	}

	if s, _, _ := normalize(State{Effect: "spin"}, prev); s.Effect != "off" {
		t.Fatalf("empty palette must turn off, got %q", s.Effect)
	}
	if s, _, _ := normalize(State{Effect: "rainbow"}, prev); s.Effect != "rainbow" {
		t.Fatalf("rainbow needs no palette, got %q", s.Effect)
	}
	for _, bad := range []State{{Colors: []string{"zz"}}, {Colors: []string{"fff"}}, {Effect: "disco", Colors: []string{"ffffff"}}} {
		if _, _, err := normalize(bad, prev); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: want ErrInvalid, got %v", bad, err)
		}
	}
}

func TestFrame(t *testing.T) {
	pal := []Color{{255, 0, 0}, {0, 0, 255}}
	for _, e := range Effects {
		s := State{Effect: e, Brightness: 100, Speed: 1}
		for _, ph := range []float64{0, 0.7, 3.3, 123.4} {
			if f := Frame(s, pal, ph, sound.Levels{}); len(f) != DefaultLeds {
				t.Fatalf("%s: len %d", e, len(f))
			}
		}
	}

	f := Frame(State{Effect: "static", Brightness: 50}, pal, 0, sound.Levels{})
	if f[0] != (Color{128, 0, 0}) || f[1] != (Color{0, 0, 128}) || f[2] != (Color{128, 0, 0}) {
		t.Fatalf("static 50%%: %v", f)
	}
	if f := Frame(State{Effect: "off", Brightness: 100}, nil, 5, sound.Levels{}); f[0] != (Color{}) {
		t.Fatalf("off: %v", f)
	}
	spin := State{Effect: "spin", Brightness: 100}
	if a, b := Frame(spin, pal, 0, sound.Levels{}), Frame(spin, pal, 1, sound.Levels{}); a[0] == b[0] {
		t.Fatalf("spin must move: %v %v", a[0], b[0])
	}
}

type sink struct {
	mu     sync.Mutex
	frames [][]string
	err    error
}

func (s *sink) send(f []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.frames = append(s.frames, f)
	return nil
}

func (s *sink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.frames)
}

func TestAnimator(t *testing.T) {
	sk := &sink{}
	a := New(sk.send)
	frames, cancel := a.Subscribe()
	defer cancel()

	st, err := a.Set(State{Colors: []string{"ff0000"}})
	if err != nil || st.Effect != "static" {
		t.Fatalf("%+v %v", st, err)
	}
	if got := <-frames; len(got) != HwLeds || got[0] != "ff0000" {
		t.Fatalf("subscriber frame %v", got)
	}
	if _, err := a.Set(State{Colors: []string{"ff0000"}}); err != nil || sk.count() != 1 {
		t.Fatalf("same static frame must not be resent: %d %v", sk.count(), err)
	}

	if _, err := a.Set(State{Effect: "rainbow"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Second / FPS)
	if n := sk.count(); n < 3 {
		t.Fatalf("animation sent %d frames", n)
	}

	if _, err := a.Set(State{Effect: "off"}); err != nil {
		t.Fatal(err)
	}
	n := sk.count()
	time.Sleep(3 * time.Second / FPS)
	if sk.count() != n {
		t.Fatal("old loop still running after off")
	}

	sk.mu.Lock()
	sk.err = errors.New("lapi down")
	sk.mu.Unlock()
	if _, err := a.Set(State{Colors: []string{"00ff00"}}); err == nil || errors.Is(err, ErrInvalid) {
		t.Fatalf("send error must surface: %v", err)
	}
}

type fakeAudio struct {
	mu    sync.Mutex
	lv    sound.Levels
	wants int
}

func (f *fakeAudio) Want() { f.mu.Lock(); f.wants++; f.mu.Unlock() }
func (f *fakeAudio) At(time.Duration) sound.Levels {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lv
}

func TestMusicFrames(t *testing.T) {
	pal := []Color{{255, 0, 0}, {0, 0, 255}}
	loud := sound.Levels{Level: 1, Beat: 1}
	for i := range loud.Bands {
		loud.Bands[i] = 1
	}
	for _, e := range MusicEffects {
		s := State{Effect: e, Brightness: 100}
		quiet, hot := Frame(s, pal, 0, sound.Levels{}), Frame(s, pal, 0, loud)
		sum := func(f []Color) (n int) {
			for _, c := range f {
				n += int(c.R) + int(c.G) + int(c.B)
			}
			return
		}
		if sum(hot) <= sum(quiet) {
			t.Errorf("%s: loud %d must be brighter than quiet %d", e, sum(hot), sum(quiet))
		}
	}
}

func TestMusicAuto(t *testing.T) {
	sk := &sink{}
	au := &fakeAudio{}
	// тишина: светомузыка гасит кольцо, кадр отличим от статичного зелёного
	playing := false
	var mu sync.Mutex
	a := New(sk.send)
	a.Audio = au
	a.Playing = func() bool { mu.Lock(); defer mu.Unlock(); return playing }
	a.StatePath = t.TempDir() + "/ring.json"

	if _, err := a.Set(State{Effect: "static", Colors: []string{"00ff00"}, Music: "vu"}); err != nil {
		t.Fatal(err)
	}
	if f := a.Last(); f[0] != "00ff00" {
		t.Fatalf("not playing: want static, got %v", f)
	}
	mu.Lock()
	playing = true
	mu.Unlock()
	time.Sleep(3 * time.Second / FPS)
	au.mu.Lock()
	wants := au.wants
	au.mu.Unlock()
	if a.Last()[0] == "00ff00" || wants == 0 {
		t.Fatalf("playing: music effect must take over, frame %v", a.Last())
	}
	// Выкл кольца не выключает светомузыку на время МТС.
	if st, err := a.Set(State{Effect: "off", Colors: []string{"00ff00"}, Music: "vu"}); err != nil || st.Music != "vu" {
		t.Fatalf("%+v %v", st, err)
	}

	b := New(sk.send)
	b.Audio, b.StatePath = au, a.StatePath
	if err := b.Restore(); err != nil {
		t.Fatal(err)
	}
	if st := b.State(); st.Effect != "off" || st.Music != "vu" {
		t.Fatalf("restored %+v", st)
	}

	c := New(sk.send)
	if _, err := c.Set(State{Effect: "vu", Colors: []string{"ffffff"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("music without Audio must be invalid: %v", err)
	}
}

// ringSim — кольцо, которое помнит последний кадр; agent перетирает его своим.
type ringSim struct {
	mu    sync.Mutex
	shown []string
	sends int
}

func (r *ringSim) send(f []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shown = append([]string(nil), f...)
	r.sends++
	return nil
}

func (r *ringSim) read() ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.shown...), nil
}

func (r *ringSim) agent(f []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shown = f
}

func (r *ringSim) get() ([]string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.shown, r.sends
}

var shortGuard = timings{20 * time.Millisecond, 150 * time.Millisecond, 200 * time.Millisecond}

func TestGuardRestoresAfterAgent(t *testing.T) {
	r := &ringSim{}
	a := New(r.send)
	a.guard = shortGuard
	a.Readback = r.read
	if _, err := a.Set(State{Colors: []string{"ff0000"}}); err != nil {
		t.Fatal(err)
	}
	defer a.Set(State{Effect: "off"})

	// Агент рисует индикацию и меняет её — пока меняется, не вмешиваемся.
	for _, f := range [][]string{{"0000ff", "000000"}, {"000000", "0000ff"}, {"0000ff", "0000ff"}} {
		r.agent(f)
		time.Sleep(60 * time.Millisecond)
		if shown, _ := r.get(); shown[0] == "ff0000" {
			t.Fatal("restored while agent still animating")
		}
	}
	// Агент закончил и оставил кольцо тёмным — через guardStable возвращаем своё.
	r.agent([]string{"000000", "000000"})
	time.Sleep(400 * time.Millisecond)
	if shown, _ := r.get(); shown[0] != "ff0000" || shown[1] != "ff0000" {
		t.Fatalf("not restored: %v", shown)
	}
	_, n := r.get()
	time.Sleep(200 * time.Millisecond)
	if _, m := r.get(); m != n {
		t.Fatalf("resent while ring already ours: %d -> %d", n, m)
	}
}

func TestGuardBlind(t *testing.T) {
	r := &ringSim{}
	a := New(r.send)
	a.guard = shortGuard
	if _, err := a.Set(State{Colors: []string{"ff0000"}}); err != nil {
		t.Fatal(err)
	}
	defer a.Set(State{Effect: "off"})
	r.agent([]string{"000000", "000000"})
	time.Sleep(450 * time.Millisecond)
	if shown, _ := r.get(); shown[0] != "ff0000" {
		t.Fatalf("blind resend did not restore: %v", shown)
	}
}

func TestSysfsReadback(t *testing.T) {
	dir := t.TempDir()
	write := func(ch, v int) {
		d := filepath.Join(dir, "led"+strconv.Itoa(ch))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "brightness"), []byte(strconv.Itoa(v)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Снято с колонки: кадр, где диод i = (3i+1, 3i+2, 3i+3), читается так.
	dump := []int{29, 28, 30, 32, 31, 33, 35, 34, 36, 2, 1, 3, 5, 4, 6, 8, 7, 9, 11, 10, 12,
		14, 13, 15, 17, 16, 18, 20, 19, 21, 23, 22, 24, 26, 25, 27, 37, 38, 39}
	for i, v := range dump {
		write(i+1, v)
	}
	got, err := SysfsReadback(dir, 13)()
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != "222324" || got[1] != "010203" || got[12] != "252627" {
		t.Fatalf("порядок в превью: %v", got)
	}
	for i, h := range LAPIFrame(got) {
		if want := (Color{uint8(3*i + 1), uint8(3*i + 2), uint8(3*i + 3)}).Hex(); h != want {
			t.Errorf("диод %d: %s, want %s", i, h, want)
		}
	}
	if SysfsReadback(t.TempDir(), 2) != nil {
		t.Fatal("no channels must give nil")
	}
}

func TestTop(t *testing.T) {
	ring := []Color{{1, 0, 0}, {2, 0, 0}, {3, 0, 0}}
	f := withTop(ring, State{Brightness: 100})
	if len(f) != HwLeds || f[11] != (Color{3, 0, 0}) || f[12] != (Color{1, 0, 0}) {
		t.Fatalf("follow: %v", f)
	}
	f = withTop(ring, State{Brightness: 50, Top: "ff0000"})
	if f[12] != (Color{128, 0, 0}) || f[0] != (Color{1, 0, 0}) {
		t.Fatalf("own color at 50%%: %v", f)
	}
	if _, _, err := normalize(State{Colors: []string{"ffffff"}, Top: "xyz"}, State{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad top: %v", err)
	}
}

func TestMusicSettings(t *testing.T) {
	// Старый ring.json: music без music_on — светомузыка под поток.
	s, _, err := normalize(State{Effect: "comet", Colors: []string{"ff8c20"}, Music: "spectrum"}, State{})
	if err != nil || s.MusicOn != MusicStream || s.Effect != "comet" {
		t.Fatalf("legacy music: %+v %v", s, err)
	}
	// Старое имя режима "mts".
	s, _, err = normalize(State{Effect: "off", MusicOn: "mts", Music: "vu"}, State{})
	if err != nil || s.MusicOn != MusicStream {
		t.Fatalf("legacy mts: %+v %v", s, err)
	}
	// Старый API: светомузыка как эффект кольца — всегда.
	s, _, err = normalize(State{Effect: "beat", Colors: []string{"ffffff"}}, State{})
	if err != nil || s.MusicOn != MusicAlways || s.Music != "beat" || s.Effect != "off" {
		t.Fatalf("legacy effect: %+v %v", s, err)
	}
	if _, _, err := normalize(State{MusicOn: "sometimes"}, State{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad mode: %v", err)
	}

	ring := []Color{{1, 2, 3}}
	if p := musicPalette(State{MusicColors: []string{"0000ff"}}, ring); p[0] != (Color{0, 0, 255}) {
		t.Fatalf("own palette: %v", p)
	}
	if p := musicPalette(State{}, ring); p[0] != ring[0] {
		t.Fatalf("ring palette fallback: %v", p)
	}
	if p := musicPalette(State{}, nil); len(p) == 0 {
		t.Fatal("default palette")
	}

	a := New(func([]string) error { return nil })
	a.Audio = &fakeAudio{}
	a.Playing = func() bool { return false }
	st, err := a.Set(State{Effect: "off", MusicOn: MusicAlways, Music: "vu"})
	if err != nil || a.Active() != "vu" {
		t.Fatalf("always: active %q, %+v %v", a.Active(), st, err)
	}
	if _, err := a.Set(State{Effect: "off", MusicOn: MusicStream, Music: "vu"}); err != nil || a.Active() != "off" {
		t.Fatalf("mts while not playing: active %q %v", a.Active(), err)
	}
	a.Set(State{Effect: "off"})
}
