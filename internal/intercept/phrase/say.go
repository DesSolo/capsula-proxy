package phrase

import "strings"

// SayCommands подменяет текст в командах text/tts. Для озвучки нужен
// stream_id бэкенда: без него колонка зависает.
func SayCommands(orig []any, text string) ([]any, bool) {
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
			id, _ := m["stream_id"].(string)
			if strings.TrimSpace(id) == "" {
				continue
			}
			hasTTS = true
			out = append(out, with(m, "text", text))
		}
	}
	if !hasTTS {
		return nil, false
	}
	return out, true
}

func with(m map[string]any, k string, v any) map[string]any {
	n := make(map[string]any, len(m))
	for kk, vv := range m {
		n[kk] = vv
	}
	n[k] = v
	return n
}
