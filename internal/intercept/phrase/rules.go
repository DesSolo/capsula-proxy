package phrase

import (
	"log"
	"strings"

	"capsula-proxy/internal/config"
)

// Rules срабатывает, если asr_text содержит подстроку из правила (без учёта регистра):
// отдаёт Commands, если они заданы, иначе говорит Say или играет URL.
type Rules struct {
	rules []config.Rule
}

func NewRules(rules []config.Rule) *Rules { return &Rules{rules: rules} }

func (*Rules) Name() string { return "rules" }

func (h *Rules) Handle(p *Phrase) ([]any, bool) {
	asr := strings.ToLower(p.ASR)
	for _, r := range h.rules {
		if !strings.Contains(asr, strings.ToLower(r.Match)) {
			continue
		}
		switch {
		case len(r.Commands) > 0:
			log.Printf(">>> commands %q -> %d шт.", p.ASR, len(r.Commands))
			cmds := make([]any, len(r.Commands))
			for i, c := range r.Commands {
				cmds[i] = c
			}
			return cmds, true
		case r.URL != "":
			log.Printf(">>> inject %q -> %s", p.ASR, r.URL)
			return []any{MediaCommand(r.URL, r.Title, p.ID, false)}, true
		case r.Say != "":
			log.Printf(">>> say %q -> %q (drop_stream=%v)", p.ASR, r.Say, r.DropStream)
			return SayCommands(p.Commands(), r.Say, r.DropStream), true
		}
		// say_file и т.п. — не наш случай, пусть обрабатывает следующий Handler.
	}
	return nil, false
}
