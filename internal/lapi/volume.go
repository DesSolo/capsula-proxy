package lapi

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// volumeCurve[n] — raw-громкость синка master (65536 = 100%) после
// /audio_set_volume?volume=n. Кривую задаёт voice-agent, снята с колонки.
// Соседние уровни бывают с одинаковым raw, поэтому обратно — ближайший младший.
var volumeCurve = [101]int{
	0, 655, 1966, 2621, 3932, 5242, 5898, 7208, 7864, 8519,
	9175, 9830, 10485, 11141, 11796, 12451, 13107, 13107, 13762, 14417,
	14417, 15073, 15073, 15728, 15728, 16384, 17039, 17039, 17694, 17694,
	18350, 18350, 19005, 19660, 19660, 20316, 20971, 20971, 21626, 22282,
	22282, 22937, 23592, 23592, 24248, 24248, 24903, 24903, 25559, 26214,
	26869, 26869, 27525, 28180, 28180, 28835, 29491, 29491, 30146, 30801,
	31457, 32112, 32768, 33423, 34734, 35389, 36044, 36700, 37355, 38010,
	38666, 39321, 39976, 40632, 41287, 42598, 42598, 43253, 43909, 44564,
	45219, 45875, 46530, 47185, 47185, 47841, 48496, 49807, 51118, 53084,
	54394, 55705, 57671, 58327, 59637, 60293, 61603, 62259, 63569, 64225,
	65536,
}

// Volume — текущая громкость в шкале lapi (0..100) и в процентах синка.
type Volume struct {
	Level   int `json:"value"`
	Percent int `json:"percent"`
}

var rawVolumeRe = regexp.MustCompile(`:\s*(\d+)\s*/`)

// GetVolume читает громкость синка master через pactl. У lapi чтения нет,
// а громкость меняют и голосом, и кнопками — поэтому из PulseAudio.
func (c *Client) GetVolume() (Volume, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "pactl", "get-sink-volume", "master").Output()
	if err != nil {
		return Volume{}, fmt.Errorf("pactl get-sink-volume: %w", err)
	}
	raw, err := parseRawVolume(string(out))
	if err != nil {
		return Volume{}, err
	}
	return Volume{Level: levelFromRaw(raw), Percent: (raw*100 + 32768) / 65536}, nil
}

// parseRawVolume достаёт raw первого канала из
// "Volume: front-left: 14417 /  22% / -39.46 dB, ...".
func parseRawVolume(s string) (int, error) {
	m := rawVolumeRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("pactl: не разобрать громкость: %q", s)
	}
	return strconv.Atoi(m[1])
}

func levelFromRaw(raw int) int {
	best := 0
	for n, v := range volumeCurve {
		if abs(v-raw) < abs(volumeCurve[best]-raw) {
			best = n
		}
	}
	return best
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// WatchVolume шлёт в fn текущую громкость, затем каждое её изменение (pactl subscribe),
// пока не отменён ctx или не умер pactl.
func (c *Client) WatchVolume(ctx context.Context, fn func(Volume)) error {
	cmd := exec.CommandContext(ctx, "pactl", "subscribe")
	// Прокси убили или он упал — pactl умирает следом, а не висит сиротой у init.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("pactl subscribe: %w", err)
	}
	last := Volume{Level: -1}
	emit := func() {
		if v, err := c.GetVolume(); err == nil && v != last {
			last = v
			fn(v)
		}
	}
	emit()
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		// "Event 'change' on sink #6"; sink-input не нужен — у него свой "sink-input #".
		if strings.Contains(sc.Text(), "' on sink #") {
			emit()
		}
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("pactl subscribe: %w", err)
}
