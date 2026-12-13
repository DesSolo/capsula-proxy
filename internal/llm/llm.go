// Package llm — клиент OpenAI-совместимого chat completions (DeepSeek и т.п.).
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var ErrRateLimit = errors.New("llm: превышен лимит запросов")

type Client struct {
	BaseURL   string // по умолчанию https://api.deepseek.com
	Key       string
	Model     string // по умолчанию deepseek-flash
	System    string
	MaxTokens int
	Effort    string         // reasoning_effort для думающих моделей; пусто — не шлём
	Extra     map[string]any // доп. поля тела запроса (thinking и т.п.)
	HTTP      *http.Client
}

func New(key string) *Client {
	return &Client{
		BaseURL: "https://api.deepseek.com",
		Key:     key,
		Model:   "deepseek-flash",
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

// Turn — прошлый обмен в диалоге: вопрос и прозвучавший ответ.
type Turn struct {
	Q, A string
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Ask задаёт вопрос с историей диалога и возвращает текст ответа.
func (c *Client) Ask(ctx context.Context, history []Turn, question string) (string, error) {
	msgs := []message{}
	if c.System != "" {
		msgs = append(msgs, message{"system", c.System})
	}
	for _, t := range history {
		msgs = append(msgs, message{"user", t.Q}, message{"assistant", t.A})
	}
	msgs = append(msgs, message{"user", question})
	req := map[string]any{}
	for k, v := range c.Extra {
		req[k] = v
	}
	req["model"], req["messages"] = c.Model, msgs
	if c.MaxTokens > 0 {
		req["max_tokens"] = c.MaxTokens
	}
	if c.Effort != "" {
		req["reasoning_effort"] = c.Effort
	}
	body, _ := json.Marshal(req)
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Authorization", "Bearer "+c.Key)
	resp, err := c.HTTP.Do(hr)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", ErrRateLimit
	}
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Choices []struct {
			Message message `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rb, &out); err != nil {
		return "", fmt.Errorf("llm: %s: %.200s", resp.Status, rb)
	}
	if out.Error != nil {
		return "", fmt.Errorf("llm: %s: %s", resp.Status, out.Error.Message)
	}
	if len(out.Choices) == 0 || strings.TrimSpace(out.Choices[0].Message.Content) == "" {
		return "", errors.New("llm: пустой ответ")
	}
	return out.Choices[0].Message.Content, nil
}
