package service

import (
	"context"
	"slices"
	"strings"

	"github.com/jameynakama/whatnow/internal/domain"
)

// TicketMatch decides which open tasks a feed's tickets may refresh. The runner uses it to pick
// candidates, and RefreshTickets uses it again inside its transaction, so that both apply one rule.
type TicketMatch struct {
	listed  map[string]bool
	holders map[string]int
	labels  map[int64][]string
}

// foldTicketKey is the form in which a ticket's key matches a task's ref label.
func foldTicketKey(key string) string { return strings.ToUpper(strings.TrimSpace(key)) }

// NewTicketMatch reads the refs of the open tasks among tasks. listed holds every key the feed
// listed.
func NewTicketMatch(tasks []domain.Task, listed []string) TicketMatch {
	m := TicketMatch{listed: map[string]bool{}, holders: map[string]int{}, labels: map[int64][]string{}}
	for _, key := range listed {
		m.listed[foldTicketKey(key)] = true
	}
	for _, t := range tasks {
		if t.Status != domain.StatusOpen || t.DeletedAt != nil {
			continue
		}
		var labels []string
		for _, ref := range t.Refs {
			// A label is compared upper-cased but not trimmed, as a task's ref has always been.
			if label := strings.ToUpper(ref.Label); !slices.Contains(labels, label) {
				labels = append(labels, label)
				m.holders[label]++
			}
		}
		m.labels[t.ID] = labels
	}
	return m
}

// Key returns the ticket key that refreshes the task, upper-cased. A task has one only when exactly
// one of its refs is a listed key and no other open task holds that key, since otherwise the ticket
// that names it is a guess.
func (m TicketMatch) Key(taskID int64) (string, bool) {
	var key string
	for _, label := range m.labels[taskID] {
		if !m.listed[label] {
			continue
		}
		if key != "" {
			return "", false
		}
		key = label
	}
	if key == "" || m.holders[key] != 1 {
		return "", false
	}
	return key, true
}

func readOpenTasks(ctx context.Context, q querier) ([]domain.Task, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE deleted_at IS NULL AND status = ? ORDER BY id`, domain.StatusOpen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []domain.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}
