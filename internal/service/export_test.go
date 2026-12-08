package service

import (
	"context"
	"database/sql"
)

var (
	TicketTitleRule = ticketTitleRule
	TicketNotesRule = ticketNotesRule
)

// TicketRecordOf reads a task's record, or nil when it has none.
func (s *Service) TicketRecordOf(ctx context.Context, taskID int64) (*TicketRecord, error) {
	return ticketRecord(ctx, s.db, taskID)
}

// SetTicketRecord gives a task the record that an earlier refresh would have left it.
func (s *Service) SetTicketRecord(ctx context.Context, taskID int64, rec TicketRecord) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		return writeTicketRecord(ctx, tx, taskID, normalizeTicketRecord(rec))
	})
}

// DB gives a test the connection, to break a write that the service itself would never refuse.
func (s *Service) DB() *sql.DB { return s.db }
