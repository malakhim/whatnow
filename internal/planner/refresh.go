package planner

import (
	"context"
	"log"
)

// SetTicketRefresh sets the refresh that StartDay runs when it starts the day, before the first
// plan. Call it before the planner is used. With none set, StartDay refreshes nothing.
func (p *Planner) SetTicketRefresh(fn func(ctx context.Context) error) {
	p.refresh = fn
}

// refreshTickets runs the refresh. A failure is logged and never stops the day, since the plan
// reads the notes it has.
func (p *Planner) refreshTickets(ctx context.Context) {
	if p.refresh == nil {
		return
	}
	if err := p.refresh(ctx); err != nil {
		log.Printf("ticket refresh: %v", err)
	}
}
