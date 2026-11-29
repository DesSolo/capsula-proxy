package phrase

import (
	"encoding/json"
	"testing"

	"capsula-proxy/internal/config"
)

func TestSayRule(t *testing.T) {
	for _, tc := range []struct {
		name       string
		commands   string
		dropStream bool
		want       string
	}{
		{name: "без tts", commands: `[{"type":"text","text":"ответ VK"}]`},
		{name: "без id", commands: `[{"type":"tts","text":"ответ VK"}]`},
		{name: "пустой id", commands: `[{"type":"tts","stream_id":" "}]`},
		{name: "drop_stream", commands: `[{"type":"tts","stream_id":"server-id"}]`, dropStream: true},
		{
			name:     "с id",
			commands: `[{"type":"text","text":"ответ VK"},{"type":"tts","stream_id":"server-id","blocking":true},{"type":"tts"}]`,
			want:     `[{"text":"наш ответ","type":"text"},{"blocking":true,"stream_id":"server-id","text":"наш ответ","type":"tts"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var original []any
			if err := json.Unmarshal([]byte(tc.commands), &original); err != nil {
				t.Fatal(err)
			}
			rules := NewRules([]config.Rule{{Match: "фраза", Say: "наш ответ", DropStream: tc.dropStream}})
			cmds, ok := rules.Handle(&Phrase{ASR: "фраза", Raw: map[string]any{"commands": original}})
			if ok != (tc.want != "") {
				t.Fatalf("подмена = %t, команды %v", ok, cmds)
			}
			if ok {
				got, err := json.Marshal(cmds)
				if err != nil || string(got) != tc.want {
					t.Fatalf("команды = %s, ошибка %v, ожидалось %s", got, err, tc.want)
				}
			}
		})
	}
}
