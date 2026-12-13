package ring

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// В LAPI диод 0 стоит на час, а в эффектах и превью — на 12 часов.
func lapiIndex(i int) int {
	if i == DefaultLeds {
		return i // отдельный верхний диод
	}
	return (i + DefaultLeds - 1) % DefaultLeds
}

// LAPIFrame переводит полный кадр из порядка превью в порядок диодов колонки.
func LAPIFrame(frame []string) []string {
	out := make([]string, HwLeds)
	for i, color := range frame {
		out[lapiIndex(i)] = color
	}
	return out
}

// SysfsReadback читает, что горит на кольце, из /sys/class/leds. Раскладка
// снята с устройства: тройка led{3t+1..3t+3} (IS31FL3236) — диод LAPI (t+ringShift) mod 12
// в порядке G, R, B; верхний диод (AW2013) — led37..39 в порядке R, G, B.
// Возвращает leds цветов в порядке кадра. nil — каналов нет.
func SysfsReadback(dir string, leds int) func() ([]string, error) {
	if _, err := os.Stat(filepath.Join(dir, "led1", "brightness")); err != nil {
		return nil
	}
	read := func(ch int) (uint8, error) {
		b, err := os.ReadFile(filepath.Join(dir, "led"+strconv.Itoa(ch), "brightness"))
		if err != nil {
			return 0, err
		}
		v, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || v < 0 || v > 255 {
			return 0, fmt.Errorf("led%d: %q", ch, b)
		}
		return uint8(v), nil
	}
	rgb := func(r, g, b int) (Color, error) {
		var c Color
		var err error
		if c.R, err = read(r); err != nil {
			return c, err
		}
		if c.G, err = read(g); err != nil {
			return c, err
		}
		c.B, err = read(b)
		return c, err
	}
	return func() ([]string, error) {
		out := make([]string, min(leds, ringLeds+1))
		for i := range out {
			var c Color
			var err error
			if i < ringLeds {
				t := (lapiIndex(i) - ringShift + ringLeds) % ringLeds
				c, err = rgb(3*t+2, 3*t+1, 3*t+3)
			} else {
				c, err = rgb(37, 38, 39)
			}
			if err != nil {
				return nil, err
			}
			out[i] = c.Hex()
		}
		return out, nil
	}
}

// Кольцо в sysfs: 12 диодов, тройка t — диод LAPI (t+ringShift) mod 12.
const (
	ringLeds  = 12
	ringShift = 9
)
