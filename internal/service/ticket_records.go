package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/jameynakama/whatnow/internal/domain"
)

// TicketRecord is what the ticket refresh last wrote to a task: its title, and the ticket text at
// the end of its notes. An empty Notes means the notes end with no ticket text.
type TicketRecord struct {
	Title string
	Notes string
}

// TicketText is one ticket's title and notes, matched to the open task it refreshes. Key is the
// ticket's key, which the task must still hold as a ref, alone among open tasks, when the refresh
// writes.
type TicketText struct {
	TaskID int64
	Key    string
	Title  string
	Notes  string
}

func trimEnd(s string) string { return strings.TrimRightFunc(s, unicode.IsSpace) }

// ticketTitleRule returns the task's new title and its new record. A task with no record, or a title
// that equals its record or the ticket's, takes the ticket's title. Any other title is the user's,
// so the title and its record stay.
func ticketTitleRule(title string, rec *TicketRecord, ticket string) (next, record string) {
	ticket = strings.TrimSpace(ticket)
	trimmed := strings.TrimSpace(title)
	if rec == nil || trimmed == strings.TrimSpace(rec.Title) || trimmed == ticket {
		return ticket, ticket
	}
	return title, rec.Title
}

// ticketNotesRule returns the task's new notes and the new record of the ticket text at their end.
// The first rule that applies decides. Trailing whitespace counts in no comparison.
func ticketNotesRule(notes, rec, ticket string) (next, record string) {
	notes, rec, ticket = trimEnd(notes), trimEnd(rec), trimEnd(ticket)
	switch {
	case ticket == "":
		// A feed that failed to read a description must wipe nothing.
		return notes, rec
	case notes == "":
		return ticket, ticket
	case rec != "" && strings.HasSuffix(notes, rec):
		return joinNotes(strings.TrimSuffix(notes, rec), ticket), ticket
	case strings.HasSuffix(notes, ticket):
		return notes, ticket
	case rec == "":
		return joinNotes(notes, ticket), ticket
	}
	return notes, rec
}

func joinNotes(user, ticket string) string {
	user = trimEnd(user)
	if user == "" {
		return ticket
	}
	return user + "\n\n" + ticket
}

// CreateTicketTask makes a task from a ticket's text and records that text with it, in one
// transaction. A task made in two writes could be left with no record if the second never ran, and
// the next refresh would then take the ticket's own copy for the user's notes and add it a second
// time.
func (s *Service) CreateTicketTask(ctx context.Context, batch int64, f TaskFields) (domain.Task, error) {
	return s.createTask(ctx, batch, f, func(tx *sql.Tx, t domain.Task) error {
		return writeTicketRecord(ctx, tx, t.ID, normalizeTicketRecord(TicketRecord{Title: t.Title, Notes: t.Notes}))
	})
}

func normalizeTicketRecord(r TicketRecord) TicketRecord {
	return TicketRecord{Title: strings.TrimSpace(r.Title), Notes: trimEnd(r.Notes)}
}

// RefreshTickets brings each task's title and notes up to date with its ticket, in one transaction.
// listed holds every key the feed listed. It decides on each task, its refs, and its record as they
// are now, not as the caller read them, because the feed request that precedes it can take long
// enough for the user to edit a task. A task is skipped when it is no longer open, when it no
// longer holds its ticket's key alone among open tasks, or when its refs now hold a second listed
// key. A field is written only when its text changes, and every change goes in one batch by the
// user, opened at the first change. It returns that batch, or 0 when nothing changed. Records sit
// outside the tasks, so undoing the batch leaves them as they are.
func (s *Service) RefreshTickets(ctx context.Context, listed []string, tickets []TicketText) (int64, error) {
	for _, tk := range tickets {
		if strings.TrimSpace(tk.Title) == "" {
			return 0, fmt.Errorf("%w: ticket for task %d has no title", ErrInvalid, tk.TaskID)
		}
		if strings.TrimSpace(tk.Key) == "" {
			return 0, fmt.Errorf("%w: ticket for task %d has no key", ErrInvalid, tk.TaskID)
		}
	}
	var batch int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		tasks, err := readOpenTasks(ctx, tx)
		if err != nil {
			return err
		}
		match := NewTicketMatch(tasks, listed)
		for _, tk := range tickets {
			task, err := liveTask(ctx, tx, tk.TaskID)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if key, ok := match.Key(task.ID); !ok || key != foldTicketKey(tk.Key) {
				continue
			}
			old, err := ticketRecord(ctx, tx, task.ID)
			if err != nil {
				return err
			}
			var oldNotes string
			if old != nil {
				oldNotes = old.Notes
			}
			title, recTitle := ticketTitleRule(task.Title, old, tk.Title)
			notes, recNotes := ticketNotesRule(task.Notes, oldNotes, tk.Notes)

			after := task
			if title != task.Title {
				after.Title = title
			}
			if notes != trimEnd(task.Notes) {
				after.Notes = notes
			}
			if after.Title != task.Title || after.Notes != task.Notes {
				if batch == 0 {
					res, err := tx.ExecContext(ctx, `INSERT INTO batches (actor, created_at) VALUES (?, ?)`,
						domain.ActorUser, formatTime(s.now()))
					if err != nil {
						return err
					}
					if batch, err = res.LastInsertId(); err != nil {
						return err
					}
				}
				after.UpdatedAt = s.now().UTC()
				if err := writeTask(ctx, tx, after); err != nil {
					return err
				}
				if err := record(ctx, tx, batch, actionUpdate, entityTask, task.ID, task, after); err != nil {
					return err
				}
			}

			next := TicketRecord{Title: recTitle, Notes: recNotes}
			if old == nil || *old != next {
				if err := writeTicketRecord(ctx, tx, task.ID, next); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return batch, nil
}

// ticketRecord returns a task's record, or nil when it has none.
func ticketRecord(ctx context.Context, q querier, taskID int64) (*TicketRecord, error) {
	var r TicketRecord
	err := q.QueryRowContext(ctx, `SELECT title, notes FROM ticket_records WHERE task_id = ?`, taskID).Scan(&r.Title, &r.Notes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func writeTicketRecord(ctx context.Context, tx *sql.Tx, taskID int64, r TicketRecord) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO ticket_records (task_id, title, notes) VALUES (?, ?, ?)
		 ON CONFLICT(task_id) DO UPDATE SET title = excluded.title, notes = excluded.notes`,
		taskID, r.Title, r.Notes)
	return err
}
