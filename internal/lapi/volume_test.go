package lapi

import "testing"

func TestParseRawVolume(t *testing.T) {
	raw, err := parseRawVolume("Volume: front-left: 14417 /  22% / -39.46 dB,   front-right: 14417 /  22% / -39.46 dB\n        balance 0.00\n")
	if err != nil || raw != 14417 {
		t.Fatalf("got %d, %v", raw, err)
	}
	if _, err := parseRawVolume("Failed to get sink volume"); err == nil {
		t.Fatal("ждали ошибку")
	}
}

func TestLevelFromRaw(t *testing.T) {
	for _, c := range []struct{ raw, want int }{
		{0, 0},
		{14417, 19}, // 19 и 20 дают одно raw — берём младший
		{5898, 6},
		{65536, 100},
		{14000, 18}, // не из таблицы — ближайший (13762)
	} {
		if got := levelFromRaw(c.raw); got != c.want {
			t.Errorf("levelFromRaw(%d) = %d, want %d", c.raw, got, c.want)
		}
	}
}
