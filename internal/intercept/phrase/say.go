package phrase

// SayCommands подменяет текст в командах text/tts бэкенда на свой, остальные
// поля оставляет как есть. Если tts в ответе не было, добавляет text+tts.
func SayCommands(orig []any, text string, dropStream bool) []any {
	var out []any
	hasTTS := false
	for _, c := range orig {
		m, ok := c.(map[string]any)
		if !ok {
			continue
		}
		switch m["type"] {
		case "text":
			out = append(out, with(m, "text", text))
		case "tts":
			hasTTS = true
			n := with(m, "text", text)
			if dropStream {
				delete(n, "stream_id")
			}
			out = append(out, n)
		}
	}
	if !hasTTS {
		out = []any{
			map[string]any{"type": "text", "text": text},
			map[string]any{"type": "tts", "text": text, "blocking": true, "normalize": true},
		}
	}
	return out
}

func with(m map[string]any, k string, v any) map[string]any {
	n := make(map[string]any, len(m))
	for kk, vv := range m {
		n[kk] = vv
	}
	n[k] = v
	return n
}
