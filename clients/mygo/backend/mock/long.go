package mock

import (
	"fmt"
	"strings"

	"koto/clients/mygo/backend"
)

// LongChat is a conversation of n entries as an agent's session has them:
// prompts, replies of several paragraphs with links and code, and runs of
// tool calls.
func LongChat(n int) []backend.Event {
	evs := make([]backend.Event, 0, n)
	for i := range n {
		ev := backend.Event{T: backend.EvMsg, ID: fmt.Sprintf("long%d", i), Role: backend.RoleAssistant, TS: 1797969600 + float64(i)}
		switch i % 8 {
		case 0:
			ev.Role, ev.Text = backend.RoleUser, fmt.Sprintf("prompt %d: please look at notes/x%d.md and run the tests again", i, i)
		case 2, 3, 4, 6:
			ev.T, ev.Role, ev.Name, ev.Summary, ev.Out = backend.EvTool, "", "bash", fmt.Sprintf("go test ./pkg%d", i), strings.Repeat("ok  pkg 0.1s\n", 10)
		default:
			ev.Text = fmt.Sprintf("reply %d: **done**, see `notes/out%d.md` and https://example.com/%d for the numbers.\n\n", i, i, i) +
				strings.Repeat("The run goes over every row of the table and writes down what it found there, with the time it took. ", 4) +
				"\n\n- first *point* of the list\n- second point with `code`\n\n```go\n" + strings.Repeat("func f(x int) int { return x + 1 }\n", 8) + "```\n\nThat is all."
		}
		evs = append(evs, ev)
	}
	return evs
}
