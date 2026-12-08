package planner

import (
	"context"
	"errors"

	"github.com/jameynakama/whatnow/internal/domain"
	"github.com/jameynakama/whatnow/internal/service"
)

// Today is the state of the day for the home screen. Day and Plan are nil until the day starts.
type Today struct {
	Date domain.Date  `json:"date"`
	Day  *domain.Day  `json:"day"`
	Plan *domain.Plan `json:"plan"`
	// Unplanned are eligible tasks the plan leaves out, in fallback order.
	Unplanned []int64 `json:"unplanned"`
	// Blocked are eligible tasks still waiting on an open task.
	Blocked []int64 `json:"blocked"`
}

func (p *Planner) Today(ctx context.Context) (Today, error) {
	st, err := p.gather(ctx, false)
	if err != nil {
		return Today{}, err
	}
	if d := st.day; d != nil && d.WrappedAt != nil && d.Summary != "" && d.Reflection == "" {
		p.fillReflection(*d)
	}
	t := Today{Date: st.facts.Today, Day: st.day, Plan: st.plan, Unplanned: []int64{}, Blocked: []int64{}}
	planned := map[int64]bool{}
	if st.plan != nil {
		for _, e := range st.plan.Entries {
			planned[e.TaskID] = true
		}
	}
	for _, tf := range st.facts.Tasks {
		if !planned[tf.Task.ID] {
			t.Unplanned = append(t.Unplanned, tf.Task.ID)
		}
		if len(tf.BlockedBy) > 0 {
			t.Blocked = append(t.Blocked, tf.Task.ID)
		}
	}
	return t, nil
}

// StartDay starts today at a pace and makes its first plan. First, if the last day was never
// wrapped up, it closes that day with the triage from the morning's reconcile; with no such day,
// the triage is ignored. If today started but its first plan was never saved (the request was
// cancelled, say), starting again makes that plan and keeps the pace already chosen. A day that
// has a plan can't start again. When StartDay starts the day, it refreshes the tickets' tasks once
// the day exists and before its first plan. A start that resumes a day refreshes nothing. Starts
// and replans take turns: one that arrives while a start refreshes waits for the start's plan.
func (p *Planner) StartDay(ctx context.Context, pace domain.Pace, moodNote string, triage []Triage) (domain.Day, domain.Plan, error) {
	last, err := p.unwrapped(ctx)
	if err != nil {
		return domain.Day{}, domain.Plan{}, err
	}
	if last != nil {
		if _, _, err := p.Close(ctx, *last, triage, ""); err != nil {
			return domain.Day{}, domain.Plan{}, err
		}
	}
	p.lock()
	defer p.mu.Unlock()
	day, err := p.svc.StartDay(ctx, p.Date(), pace, moodNote)
	resumed := false
	if started := err; errors.Is(started, service.ErrConflict) {
		if day, err = p.svc.GetDay(ctx, p.Date()); err == nil {
			if _, err = p.svc.LatestPlan(ctx, day.ID); err == nil {
				err = started
			} else if errors.Is(err, service.ErrNotFound) {
				err, resumed = nil, true
			}
		}
	}
	if err != nil {
		return domain.Day{}, domain.Plan{}, err
	}
	// The attempt that started the day may have sent its request already, and a day gets one.
	if !resumed {
		p.refreshTickets(ctx)
	}
	plan, err := p.replan(ctx, domain.TriggerMorning, "")
	return day, plan, err
}
