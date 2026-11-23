package admin

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatic(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("с диска"), 0o644); err != nil {
		t.Fatal(err)
	}
	disk, err := Web(dir)
	if err != nil {
		t.Fatal(err)
	}
	missing, err := Web(filepath.Join(dir, "нет"))
	if err == nil {
		t.Fatal("ожидалась ошибка для несуществующего каталога")
	}
	for _, tc := range []struct {
		name, path, want string
		web              fs.FS
	}{
		{"вшитая страница", "/", `<script src="app.js">`, nil},
		{"вшитый скрипт", "/app.js", "function", nil},
		{"вшитый стиль", "/style.css", ":root", nil},
		{"с диска", "/", "с диска", disk},
		{"каталога нет", "/", "<!doctype html>", missing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(Handler(nopController{}, nil, nil, tc.web, "", ""))
			defer srv.Close()
			resp, err := http.Get(srv.URL + tc.path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), tc.want) {
				t.Fatalf("GET %s: %d, нет %q", tc.path, resp.StatusCode, tc.want)
			}
		})
	}
}
