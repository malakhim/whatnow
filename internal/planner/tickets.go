package planner

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/jameynakama/whatnow/internal/facts"
	"github.com/jameynakama/whatnow/internal/integrations"
)

// maxTicketKeys caps one lookup, as every ticket integration caps a pull.
const maxTicketKeys = 50

// SetTicketDetails sets the lookup that gather asks for live ticket details before a model call.
// Call it before the planner is used. With none set, no details are asked for.
func (p *Planner) SetTicketDetails(fn func(ctx context.Context, keys []string) (map[string]string, error)) {
	p.details = fn
}

// TicketDetails looks up details for keys through the lookup. It returns integrations.ErrNoDetails
// when no lookup is set. The result's keys are trimmed and upper-cased.
func (p *Planner) TicketDetails(ctx context.Context, keys []string) (map[string]string, error) {
	if p.details == nil {
		return nil, integrations.ErrNoDetails
	}
	return p.details(ctx, keys)
}

// foldKey is the form in which a lookup's result names a key.
func foldKey(label string) string { return strings.ToUpper(strings.TrimSpace(label)) }

// ticketKeys returns the ref labels of the eligible tasks, in list order and then ref order. It
// skips blank labels and repeats that differ only in case, keeps the first spelling, and stops
// at maxTicketKeys.
func ticketKeys(tasks []facts.TaskFacts) []string {
	var keys []string
	seen := map[string]bool{}
	for _, tf := range tasks {
		for _, r := range tf.Task.Refs {
			folded := foldKey(r.Label)
			if folded == "" || seen[folded] {
				continue
			}
			seen[folded] = true
			keys = append(keys, strings.TrimSpace(r.Label))
			if len(keys) == maxTicketKeys {
				return keys
			}
		}
	}
	return keys
}

// addTicketDetails asks for the details of the eligible tasks' refs and puts them in the facts. A
// failed lookup is logged and flagged in the facts, and the model call goes on without details.
func (p *Planner) addTicketDetails(ctx context.Context, f *facts.Facts) {
	keys := ticketKeys(f.Tasks)
	if len(keys) == 0 {
		return
	}
	details, err := p.details(ctx, keys)
	if errors.Is(err, integrations.ErrNoDetails) {
		return
	}
	if err != nil {
		log.Printf("ticket details: %v", err)
		f.TicketsUnavailable = true
		return
	}
	for i := range f.Tasks {
		tf := &f.Tasks[i]
		seen := map[string]bool{}
		for _, r := range tf.Task.Refs {
			folded := foldKey(r.Label)
			if text := details[folded]; text != "" && !seen[folded] {
				seen[folded] = true
				tf.Tickets = append(tf.Tickets, facts.TicketLine{Label: strings.TrimSpace(r.Label), Text: text})
			}
		}
	}
}
