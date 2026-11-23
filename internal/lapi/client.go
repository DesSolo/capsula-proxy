package lapi

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Client — тонкая обёртка над локальным API voice-agent (lapi, :80).
// Транспорт: GET с url-encoded query (сырой UTF-8 ломает парсер сервера).
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func NewClient(baseURL string) *Client {
	if baseURL == "" {
		baseURL = "http://127.0.0.1:80"
	}
	return &Client{BaseURL: baseURL, HTTP: &http.Client{Timeout: 8 * time.Second}}
}

func (c *Client) get(path string, q url.Values) ([]byte, error) {
	u := c.BaseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	resp, err := c.HTTP.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lapi %s: %s", path, resp.Status)
	}
	return body, nil
}

// Phrase вбрасывает text как распознанную реплику пользователя (штатный флоу:
// ASR-текст -> интент -> команды). колонка отвечает как на обычную команду.
func (c *Client) Phrase(text string) error {
	_, err := c.get("/create_text_phrase", url.Values{"text": {text}})
	return err
}

// Say произносит text дословно — через навык «повтори за мной».
func (c *Client) Say(text string) error {
	return c.Phrase("повтори за мной " + text)
}

// SetVolume выставляет громкость (PulseAudio sink master).
func (c *Client) SetVolume(n int) error {
	_, err := c.get("/audio_set_volume", url.Values{"volume": {strconv.Itoa(n)}})
	return err
}

// RGBLeds — сколько цветов слать в /rgb_control. С запасом: лишние колонка игнорирует.
const RGBLeds = 32

// SetRGB красит кольцо: палитра RRGGBB повторяется по кругу до RGBLeds диодов
// (длиннее палитра уходит целиком).
// Пустая палитра гасит кольцо. Формат colors — склеенные hex без '#', как в rgb.sh.
func (c *Client) SetRGB(palette []string) error {
	if len(palette) == 0 {
		palette = []string{"000000"}
	}
	for _, p := range palette {
		if !isHex6(p) {
			return fmt.Errorf("цвет %q: нужно 6 hex-символов", p)
		}
	}
	n := max(RGBLeds, len(palette))
	buf := make([]byte, 0, n*6)
	for i := range n {
		buf = append(buf, palette[i%len(palette)]...)
	}
	_, err := c.get("/rgb_control", url.Values{"colors": {string(buf)}})
	return err
}

func isHex6(s string) bool {
	if len(s) != 6 {
		return false
	}
	for _, r := range s {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f' || 'A' <= r && r <= 'F') {
			return false
		}
	}
	return true
}
