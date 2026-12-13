package phrase

import (
	"context"
	"errors"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"capsula-proxy/internal/llm"
)

// Asker — LLM: история диалога + вопрос -> ответ текстом.
type Asker interface {
	Ask(ctx context.Context, history []llm.Turn, question string) (string, error)
}

// Speaker произносит текст дословно (lapi «повтори за мной»).
type Speaker interface {
	Say(text string) error
}

// LLM ловит фразы с префиксом («спроси …»), отвечает колонке пустым списком
// команд и в фоне спрашивает LLM, а ответ говорит через Speaker. Синхронно
// ждать LLM в /phrase/result нельзя: ответ идёт секунды. Свой tts тоже нельзя:
// без stream_id бэкенда колонка виснет и перезагружается.
//
// Диалог: последние Turns обменов уходят в LLM вместе с вопросом. После
// Idle тишины история сбрасывается.
type LLM struct {
	Asker    Asker
	Speaker  Speaker
	Prefixes []string
	MaxChars int
	Turns    int
	Idle     time.Duration
	// Dialog: к ответу бэкенда на нашу «повтори за мной» дописывается команда
	// listen — колонка снова слушает, и следующая фраза в окне DialogWindow
	// идёт в LLM без префикса.
	Dialog       bool
	DialogWindow time.Duration
	StopPhrases  []string

	mu         sync.Mutex
	history    []llm.Turn
	last       time.Time
	previous   string // последняя фраза для Маруси
	previousAt time.Time
	// sayAt — когда отправили «повтори за мной». Текст не сравниваем: ASR
	// колонки теряет тире и т.п., и дословно ответ не совпадает.
	sayAt time.Time
	until time.Time // до когда фраза без префикса считается продолжением диалога
}

const sayPrefix = "повтори за мной"

func NewLLM(a Asker, s Speaker, prefixes []string, maxChars int) *LLM {
	if len(prefixes) == 0 {
		prefixes = []string{"спроси", "нейросеть"}
	}
	if maxChars <= 0 {
		maxChars = 300
	}
	return &LLM{Asker: a, Speaker: s, Prefixes: prefixes, MaxChars: maxChars,
		Turns: 6, Idle: 5 * time.Minute}
}

func (*LLM) Name() string { return "llm" }

func (h *LLM) Handle(p *Phrase) ([]any, bool) {
	if h.Dialog {
		if cmds, ok := h.listenAfterSay(p); ok {
			return cmds, true
		}
	}
	q := h.question(p.ASR)
	if q == "" {
		return nil, false
	}
	log.Printf(">>> llm %q phrase_id=%s", q, p.ID)
	go h.answer(q)
	return []any{}, true
}

func (h *LLM) answer(q string) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	start := time.Now()
	hist := h.snapshot()
	a, err := h.Asker.Ask(ctx, hist, q)
	if err != nil {
		log.Printf("[llm] %q: %v", q, err)
		a = "Не получилось спросить нейросеть"
		if errors.Is(err, llm.ErrRateLimit) {
			a = "Лимит запросов к нейросети исчерпан. Попробуйте чуть позже."
		}
	} else {
		a = SpeakableText(a, h.MaxChars)
		if a == "" {
			a = "Не нашла ответа."
		} else {
			h.remember(llm.Turn{Q: q, A: a})
		}
		log.Printf("[llm] %q -> %q (%s, история %d)", q, a, time.Since(start).Round(time.Millisecond), len(hist))
	}
	if h.Dialog {
		h.mu.Lock()
		h.sayAt = time.Now()
		h.mu.Unlock()
	}
	if err := h.Speaker.Say(a); err != nil {
		log.Printf("[llm] say: %v", err)
	}
}

// listenAfterSay: ответ бэкенда на нашу «повтори за мной» — команды не трогаем,
// только дописываем listen и открываем окно продолжения.
func (h *LLM) listenAfterSay(p *Phrase) ([]any, bool) {
	asr := normalize(p.ASR)
	if !strings.HasPrefix(asr, sayPrefix) {
		return nil, false
	}
	h.mu.Lock()
	ours := !h.sayAt.IsZero() && time.Since(h.sayAt) < 10*time.Second
	if ours {
		h.sayAt = time.Time{}
		h.until = time.Now().Add(h.DialogWindow)
	}
	h.mu.Unlock()
	if !ours {
		return nil, false
	}
	cmds := append(append([]any(nil), p.Commands()...), map[string]any{"type": "listen"})
	log.Printf(">>> llm dialog: listen после ответа %q", p.ASR)
	return cmds, true
}

// question выбирает вопрос для LLM или запоминает обращение к Марусе.
// Озвучка ответа не считается новой репликой.
func (h *LLM) question(asr string) string {
	low := normalize(asr)
	if low == "" || strings.HasPrefix(low, sayPrefix) {
		return ""
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	open := h.Dialog && time.Now().Before(h.until)
	h.until = time.Time{}
	previous := h.previous
	h.previous = ""

	const retry = "спроси нейросеть"
	for _, pre := range h.Prefixes {
		pre = normalize(pre)
		if pre == "спроси" || pre == retry {
			if low == retry {
				if h.Idle > 0 && time.Since(h.previousAt) > h.Idle {
					return ""
				}
				return previous
			}
			if q, ok := strings.CutPrefix(low, retry+" "); ok {
				return q
			}
		}
		if pre != "" {
			if q, ok := strings.CutPrefix(low, pre+" "); ok {
				return q
			}
		}
	}
	for _, stop := range h.StopPhrases {
		if low == normalize(stop) {
			return ""
		}
	}
	if open {
		return low
	}
	h.previous, h.previousAt = asr, time.Now()
	return ""
}

// snapshot — история для нового вопроса; устаревшую сбрасывает.
func (h *LLM) snapshot() []llm.Turn {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.Idle > 0 && time.Since(h.last) > h.Idle {
		h.history = nil
	}
	return append([]llm.Turn(nil), h.history...)
}

// remember запоминает прозвучавший ответ, а не полный: дальше модель
// опирается на то, что человек услышал.
func (h *LLM) remember(t llm.Turn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.history = append(h.history, t)
	if n := len(h.history) - h.Turns; n > 0 {
		h.history = h.history[n:]
	}
	h.last = time.Now()
}

var (
	markdownLink = regexp.MustCompile(`\[([^\]\n]+)\]\(https?://[^\s)]+\)`)
	sourceRef    = regexp.MustCompile(`\s*(?:〖\d+†[^〗]*〗|【\d+†[^】]*】|\[\d+\]|\(?https?://[^\s)]+[^\s).,;!?]\)?)`)
)

// SpeakableText убирает ссылки, цитаты, markdown и переносы и режет по границе предложения
// до maxChars рун.
func SpeakableText(s string, maxChars int) string {
	s = markdownLink.ReplaceAllString(s, "$1")
	s = sourceRef.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		switch r {
		case '*', '#', '`', '_', '>', '|':
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	rs := []rune(s)
	if len(rs) <= maxChars {
		return s
	}
	cut := string(rs[:maxChars])
	if i := strings.LastIndexAny(cut, ".!?"); i > len(cut)/3 {
		return cut[:i+1]
	}
	if i := strings.LastIndex(cut, " "); i > 0 {
		return cut[:i]
	}
	return cut
}
