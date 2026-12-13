package phrase

import (
	"context"
	"testing"
	"time"

	"capsula-proxy/internal/llm"
)

type fakeAsker struct {
	got  chan string
	hist chan []llm.Turn
}

func (f fakeAsker) Ask(_ context.Context, h []llm.Turn, q string) (string, error) {
	if f.hist != nil {
		f.hist <- h
	}
	f.got <- q
	return "**Ответ.** Второе", nil
}

type fakeSpeaker struct{ said chan string }

func (f fakeSpeaker) Say(t string) error { f.said <- t; return nil }

func TestLLMHandle(t *testing.T) {
	a, s := fakeAsker{got: make(chan string, 1)}, fakeSpeaker{make(chan string, 1)}
	h := NewLLM(a, s, nil, 0)
	if _, ok := h.Handle(&Phrase{ASR: "включи кино"}); ok {
		t.Fatal("чужая фраза перехвачена")
	}
	if _, ok := h.Handle(&Phrase{ASR: "Спроси"}); ok {
		t.Fatal("пустой вопрос перехвачен")
	}
	cmds, ok := h.Handle(&Phrase{ASR: "Спроси, сколько весит Луна?"})
	if !ok || len(cmds) != 0 {
		t.Fatalf("ok=%v cmds=%v", ok, cmds)
	}
	select {
	case q := <-a.got:
		if q != "сколько весит луна" {
			t.Fatalf("вопрос %q", q)
		}
	case <-time.After(time.Second):
		t.Fatal("LLM не спросили")
	}
	if got := <-s.said; got != "Ответ. Второе" {
		t.Fatalf("сказано %q", got)
	}
}

func TestLLMDialog(t *testing.T) {
	a := fakeAsker{got: make(chan string, 1), hist: make(chan []llm.Turn, 1)}
	s := fakeSpeaker{make(chan string, 1)}
	h := NewLLM(a, s, nil, 0)
	h.Turns = 2
	ask := func(q string) []llm.Turn {
		h.Handle(&Phrase{ASR: "спроси " + q})
		hist := <-a.hist
		<-a.got
		<-s.said
		return hist
	}
	if got := ask("один"); len(got) != 0 {
		t.Fatalf("история в начале: %v", got)
	}
	ask("два")
	got := ask("три")
	if len(got) != 2 || got[0].Q != "один" || got[1].Q != "два" || got[1].A != "Ответ. Второе" {
		t.Fatalf("история %v", got)
	}
	if got := ask("четыре"); len(got) != 2 || got[0].Q != "два" {
		t.Fatalf("лимит Turns: %v", got)
	}
	h.mu.Lock()
	h.last = time.Now().Add(-h.Idle - time.Second)
	h.mu.Unlock()
	if got := ask("пять"); len(got) != 0 {
		t.Fatalf("история после паузы: %v", got)
	}
}

func TestSpeakableText(t *testing.T) {
	for _, c := range []struct {
		in   string
		max  int
		want string
	}{
		{"Снег 〖2†L6-L10〗〖3†L12〗. Ветер【1†source】.", 100, "Снег. Ветер."},
		{"По [прогнозу](https://example.org/a) дождь [1].", 100, "По прогнозу дождь."},
		{"Плюс 5 (https://example.org).", 100, "Плюс 5."},
		{"https://example.org", 100, ""},
		{"# Заголовок\n\n- пункт", 100, "Заголовок - пункт"},
		{"Первое предложение. Второе длинное предложение", 30, "Первое предложение."},
		{"одно длинное без точек вообще", 15, "одно длинное"},
	} {
		if got := SpeakableText(c.in, c.max); got != c.want {
			t.Errorf("SpeakableText(%q,%d)=%q, want %q", c.in, c.max, got, c.want)
		}
	}
}

func TestLLMDialogListen(t *testing.T) {
	a := fakeAsker{got: make(chan string, 1)}
	s := fakeSpeaker{make(chan string, 1)}
	h := NewLLM(a, s, nil, 0)
	h.Dialog, h.DialogWindow, h.StopPhrases = true, time.Minute, []string{"хватит"}

	h.Handle(&Phrase{ASR: "спроси какая река длиннее"})
	<-a.got
	<-s.said
	tts := map[string]any{"type": "tts", "stream_id": "x"}
	cmds, ok := h.Handle(&Phrase{ASR: "повтори за мной ответ  второе", Raw: map[string]any{"commands": []any{tts}}})
	if !ok || len(cmds) != 2 || cmds[1].(map[string]any)["type"] != "listen" {
		t.Fatalf("listen не дописан: ok=%v %v", ok, cmds)
	}
	if _, ok := h.Handle(&Phrase{ASR: "повтори за мной что-то"}); ok {
		t.Fatal("чужая «повтори за мной» перехвачена")
	}
	if _, ok := h.Handle(&Phrase{ASR: "а почему"}); !ok {
		t.Fatal("продолжение без префикса не перехвачено")
	}
	if q := <-a.got; q != "а почему" {
		t.Fatalf("вопрос %q", q)
	}
	<-s.said
	h.Handle(&Phrase{ASR: "повтори за мной ответ"})
	if _, ok := h.Handle(&Phrase{ASR: "хватит"}); ok {
		t.Fatal("стоп-фраза ушла в LLM")
	}
	if _, ok := h.Handle(&Phrase{ASR: "включи музыку"}); ok {
		t.Fatal("после стопа фраза ушла в LLM")
	}
}

func TestLLMRetryMarusya(t *testing.T) {
	a := fakeAsker{got: make(chan string, 1)}
	s := fakeSpeaker{make(chan string, 1)}
	h := NewLLM(a, s, nil, 0)
	h.Dialog = true
	const question = "Сколько будет 2,5 плюс 3,5?"
	for _, asr := range []string{"Спроси нейросеть", "Какая погода?", question, "повтори за мной ответ"} {
		if _, ok := h.Handle(&Phrase{ASR: asr}); ok {
			t.Fatalf("перехвачено %q", asr)
		}
	}
	cmds, ok := h.Handle(&Phrase{ASR: "Спроси, нейросеть!"})
	if !ok || len(cmds) != 0 {
		t.Fatalf("ok=%v cmds=%v", ok, cmds)
	}
	select {
	case q := <-a.got:
		if q != question {
			t.Fatalf("вопрос %q", q)
		}
	case <-time.After(time.Second):
		t.Fatal("LLM не спросили")
	}
	<-s.said
	if _, ok := h.Handle(&Phrase{ASR: "спроси нейросеть"}); ok {
		t.Fatal("повторно отправили старый вопрос")
	}
}

func TestLLMRetryRouting(t *testing.T) {
	h := NewLLM(nil, nil, nil, 0)
	h.question("старый вопрос")
	h.previousAt = time.Now().Add(-2 * h.Idle)
	if got := h.question("спроси нейросеть"); got != "" {
		t.Fatalf("отправили устаревший вопрос %q", got)
	}
	h.question("другой вопрос")
	if got := h.question("спроси нейросеть, почему небо голубое?"); got != "почему небо голубое" {
		t.Fatalf("явный вопрос %q", got)
	}
	h.Prefixes = []string{"бот"}
	if got := h.question("спроси нейросеть"); got != "" {
		t.Fatalf("сработал отключённый префикс: %q", got)
	}
}
