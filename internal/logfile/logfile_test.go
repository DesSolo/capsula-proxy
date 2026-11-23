package logfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRotate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "proxy.log")
	w, err := Open(p, 10)
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("12345678\n")) // 9 байт
	w.Write([]byte("abc\n"))      // 13 > 10 -> ротация
	if b, _ := os.ReadFile(p + ".1"); string(b) != "12345678\n" {
		t.Fatalf(".1 = %q", b)
	}
	if b, _ := os.ReadFile(p); string(b) != "abc\n" {
		t.Fatalf("current = %q", b)
	}

	// Повторное открытие дописывает и учитывает уже имеющийся размер.
	w2, err := Open(p, 10)
	if err != nil {
		t.Fatal(err)
	}
	w2.Write([]byte("defgh\n")) // 4+6 = 10, без ротации
	if b, _ := os.ReadFile(p); string(b) != "abc\ndefgh\n" {
		t.Fatalf("append = %q", b)
	}
}
