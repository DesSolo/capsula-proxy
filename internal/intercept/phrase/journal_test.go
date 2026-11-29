package phrase

import (
	"net/http/httptest"
	"testing"

	"capsula-proxy/internal/config"
	"capsula-proxy/internal/intercept"
)

func exchange(body string) *intercept.Exchange {
	return &intercept.Exchange{Req: httptest.NewRequest("POST", "/phrase/result", nil), Body: []byte(body)}
}

func TestJournalRecent(t *testing.T) {
	j := NewJournal(3)
	for _, s := range []string{"a", "b", "c", "d"} {
		j.add(Entry{ASR: s})
	}
	got := j.Recent()
	if len(got) != 3 || got[0].ASR != "d" || got[2].ASR != "b" {
		t.Fatalf("Recent = %+v", got)
	}
	var nilJ *Journal
	nilJ.add(Entry{ASR: "x"})
	if nilJ.Recent() != nil {
		t.Fatal("nil journal")
	}
}

func TestInterceptorJournal(t *testing.T) {
	j := NewJournal(5)
	it := New(NewRules([]config.Rule{{Match: "мой поток", Say: "ок"}}))
	it.Journal = j
	for _, asr := range []string{"привет", "плей мой поток"} {
		if err := it.Intercept(exchange(`{"result":{"asr_text":"` + asr + `","commands":[{"type":"tts","stream_id":"id"}]}}`)); err != nil {
			t.Fatal(err)
		}
	}
	got := j.Recent()
	if len(got) != 2 || got[0].Handler != "rules" || got[1].ASR != "привет" || got[1].Handler != "" {
		t.Fatalf("Recent = %+v", got)
	}
}
