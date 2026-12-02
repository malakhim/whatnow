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

// SetTicketDetails sets the lookup that asks for live ticket details before a model call. Call it
// before the planner is used. With none set, no details are asked for.
func (p *Planner) SetTicketDetails(fn func(ctx context.Context, keys []string) (map[string]string, error)) {
	p.details = fn
}

// TicketDetails looks up details for keys through the lookup. It returns integrations.ErrNoDetails
// when no lookup is set. The result's keys are trimmed and upper-cased. It logs any other failure,
// so a caller outside the planner, such as the chat tool, needn't.
func (p *Planner) TicketDetails(ctx context.Context, keys []string) (map[string]string, error) {
	if p.details == nil {
		return nil, integrations.ErrNoDetails
	}
	details, err := p.details(ctx, keys)
	if err != nil && !errors.Is(err, integrations.ErrNoDetails) {
		log.Printf("ticket details: %v", err)
	}
	return details, err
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
// failed lookup is flagged in the facts and the model call goes on without details. TicketDetails
// logs the failure. Call it only once a model call is certain to follow: it does nothing when no
// client was built, but it can't know whether the caller returns early. A move by hand and today's
// list never call it.
func (p *Planner) addTicketDetails(ctx context.Context, st *state) {
	if st.model == nil || p.details == nil {
		return
	}
	f := &st.facts
	keys := ticketKeys(f.Tasks)
	if len(keys) == 0 {
		return
	}
	details, err := p.TicketDetails(ctx, keys)
	if errors.Is(err, integrations.ErrNoDetails) {
		return
	}
	if err != nil {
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
