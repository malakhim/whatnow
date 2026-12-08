package planner_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jameynakama/whatnow/internal/domain"
	"github.com/jameynakama/whatnow/internal/service"
)

// refreshProbe is a fake refresh. It records how many requests the model had received, and
// whether today had started, at each call.
type refreshProbe struct {
	calls     int
	modelSeen []int
	started   []bool
	err       error
	write     func(ctx context.Context) error
}

func (f *fixture) refresh(p *refreshProbe) {
	f.planner.SetTicketRefresh(func(ctx context.Context) error {
		p.calls++
		p.modelSeen = append(p.modelSeen, len(f.model.sent))
		_, err := f.svc.GetDay(ctx, today)
		p.started = append(p.started, err == nil)
		if p.write != nil {
			if err := p.write(ctx); err != nil {
				return err
			}
		}
		return p.err
	})
}

func TestStartDayRefreshesAfterTheDayStartsAndBeforeTheFirstPlan(t *testing.T) {
	f := newFixture(t)
	task := f.task(t, service.TaskFields{Title: "Fix the login", Notes: "Story · To Do"})
	f.model.replies = []any{map[string]any{"entries": []any{entry(task.ID, domain.TierShould)}, "opening": "hi"}}
	probe := &refreshProbe{write: func(ctx context.Context) error {
		b, err := f.svc.NewBatch(ctx, domain.ActorUser)
		if err != nil {
			return err
		}
		_, err = f.svc.UpdateTask(ctx, b, task.ID, service.TaskFields{Title: task.Title, Notes: "Story · In Progress"})
		return err
	}}
	f.refresh(probe)

	if _, _, err := f.planner.StartDay(context.Background(), 3, "", nil); err != nil {
		t.Fatal(err)
	}

	if probe.calls != 1 || probe.modelSeen[0] != 0 || !probe.started[0] {
		t.Errorf("calls = %d, model requests seen = %v, day started = %v; want one call after the day started and before the model",
			probe.calls, probe.modelSeen, probe.started)
	}
	if sys := system(f.model.sent[0]); !strings.Contains(sys, "Story · In Progress") || strings.Contains(sys, "Story · To Do") {
		t.Errorf("the morning plan's prompt doesn't carry the refreshed notes:\n%s", sys)
	}
}

func TestStartDayThatResumesAnUnplannedDaySendsNoRefresh(t *testing.T) {
	f := newFixture(t)
	f.configured = false
	f.task(t, service.TaskFields{Title: "a"})
	f.start(t, 2, "")
	probe := &refreshProbe{}
	f.refresh(probe)

	day, plan, err := f.planner.StartDay(context.Background(), 3, "", nil)

	if err != nil {
		t.Fatal(err)
	}
	if probe.calls != 0 {
		t.Errorf("refresh calls = %d, want none: the first start may have sent the day's request", probe.calls)
	}
	if day.Pace != 2 || plan.Version != 1 {
		t.Errorf("day %+v, plan %+v; want the first plan at the pace already chosen", day, plan)
	}
}

func TestStartDayThatIsRefusedSendsNoRefresh(t *testing.T) {
	f := newFixture(t)
	f.configured = false
	f.task(t, service.TaskFields{Title: "a"})
	ctx := context.Background()
	probe := &refreshProbe{}
	f.refresh(probe)
	if _, _, err := f.planner.StartDay(ctx, 3, "", nil); err != nil {
		t.Fatal(err)
	}

	_, _, err := f.planner.StartDay(ctx, 3, "", nil)

	if !errors.Is(err, service.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if probe.calls != 1 {
		t.Errorf("refresh calls = %d, want the first start's one", probe.calls)
	}
}

func TestReplanLaterInTheDaySendsNoRefresh(t *testing.T) {
	f := newFixture(t)
	f.configured = false
	f.task(t, service.TaskFields{Title: "a"})
	ctx := context.Background()
	probe := &refreshProbe{}
	f.refresh(probe)
	if _, _, err := f.planner.StartDay(ctx, 3, "", nil); err != nil {
		t.Fatal(err)
	}

	if _, err := f.planner.Replan(ctx, domain.TriggerUser, "later"); err != nil {
		t.Fatal(err)
	}

	if probe.calls != 1 {
		t.Errorf("refresh calls = %d, want only the start's", probe.calls)
	}
}

func TestStartDayWithNoRefreshSetStartsAndPlans(t *testing.T) {
	f := newFixture(t)
	f.configured = false
	f.task(t, service.TaskFields{Title: "a"})
	logged := captureLog(t)

	day, plan, err := f.planner.StartDay(context.Background(), 3, "", nil)

	if err != nil {
		t.Fatal(err)
	}
	if day.Pace != 3 || plan.Version != 1 || len(plan.Entries) != 1 {
		t.Errorf("day %+v, plan %+v; want the day started and planned", day, plan)
	}
	if got := logged.String(); strings.Contains(got, "ticket refresh") {
		t.Errorf("log = %q, want no refresh to have run", got)
	}
}

func TestStartDayLogsAFailedRefreshAndPlansAnyway(t *testing.T) {
	f := newFixture(t)
	f.configured = false
	f.task(t, service.TaskFields{Title: "a"})
	logged := captureLog(t)
	f.refresh(&refreshProbe{err: errors.New("Can't reach the ticket feed — is it running?")})

	day, plan, err := f.planner.StartDay(context.Background(), 3, "", nil)

	if err != nil {
		t.Fatal(err)
	}
	if day.Pace != 3 || plan.Version != 1 || len(plan.Entries) != 1 {
		t.Errorf("day %+v, plan %+v; want the day started and planned", day, plan)
	}
	if got := logged.String(); !strings.Contains(got, "Can't reach the ticket feed — is it running?") {
		t.Errorf("log = %q, want the cause", got)
	}
}

// heldRefresh is a fake refresh that waits to be released, or for its context to end.
type heldRefresh struct {
	entered chan struct{}
	release chan struct{}
	calls   int
	write   func(ctx context.Context) error
}

func (f *fixture) holdRefresh() *heldRefresh {
	h := &heldRefresh{entered: make(chan struct{}, 1), release: make(chan struct{})}
	f.planner.SetTicketRefresh(func(ctx context.Context) error {
		h.calls++
		h.entered <- struct{}{}
		select {
		case <-h.release:
			if h.write != nil {
				return h.write(ctx)
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return h
}

func (h *heldRefresh) waitUntilEntered(t *testing.T) {
	t.Helper()
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the refresh never started")
	}
}

type started struct {
	day  domain.Day
	plan domain.Plan
	err  error
}

func (f *fixture) startAsync(ctx context.Context, pace domain.Pace) <-chan started {
	out := make(chan started, 1)
	go func() {
		day, plan, err := f.planner.StartDay(ctx, pace, "", nil)
		out <- started{day, plan, err}
	}()
	return out
}

func (f *fixture) replanAsync(ctx context.Context) <-chan started {
	out := make(chan started, 1)
	go func() {
		plan, err := f.planner.Replan(ctx, domain.TriggerUser, "later")
		out <- started{plan: plan, err: err}
	}()
	return out
}

// rewriteNotes returns a refresh write that gives the task new notes.
func (f *fixture) rewriteNotes(task domain.Task, notes string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		b, err := f.svc.NewBatch(ctx, domain.ActorUser)
		if err != nil {
			return err
		}
		_, err = f.svc.UpdateTask(ctx, b, task.ID, service.TaskFields{Title: task.Title, Notes: notes})
		return err
	}
}

// watchQueue returns a channel that gets a value each time a start or replan queues behind another.
func (f *fixture) watchQueue() <-chan struct{} {
	queued := make(chan struct{}, 4)
	f.planner.OnQueued(func() { queued <- struct{}{} })
	return queued
}

// waitQueued waits until the contender queues behind the refreshing start, and fails if it
// finishes first.
func waitQueued(t *testing.T, queued <-chan struct{}, finished <-chan started) {
	t.Helper()
	select {
	case <-queued:
	case got := <-finished:
		t.Fatalf("a contender finished while the refresh was still running: %+v", got)
	case <-time.After(5 * time.Second):
		t.Fatal("the contender never queued behind the refresh")
	}
}

func TestStartDayThatOverlapsARefreshingStartWaitsForItsPlan(t *testing.T) {
	f := newFixture(t)
	task := f.task(t, service.TaskFields{Title: "Fix the login", Notes: "Story · To Do"})
	f.model.replies = []any{map[string]any{"entries": []any{entry(task.ID, domain.TierShould)}, "opening": "hi"}}
	h := f.holdRefresh()
	h.write = f.rewriteNotes(task, "Story · In Progress")
	queued := f.watchQueue()
	ctx := context.Background()
	first := f.startAsync(ctx, 3)
	h.waitUntilEntered(t)

	second := f.startAsync(ctx, 4)
	waitQueued(t, queued, second)
	close(h.release)

	got1, got2 := <-first, <-second
	if got1.err != nil || got1.plan.Version != 1 {
		t.Errorf("first start = %+v, want the first plan", got1)
	}
	if !errors.Is(got2.err, service.ErrConflict) {
		t.Errorf("second start err = %v, want ErrConflict: the day has its plan", got2.err)
	}
	if h.calls != 1 || len(f.model.sent) != 1 {
		t.Fatalf("refresh calls = %d, model requests = %d; want one of each", h.calls, len(f.model.sent))
	}
	if sys := system(f.model.sent[0]); !strings.Contains(sys, "Story · In Progress") || strings.Contains(sys, "Story · To Do") {
		t.Errorf("the plan's prompt doesn't carry the refreshed notes:\n%s", sys)
	}
}

func TestStartDayThatWaitedOnACancelledStartResumesWithNoRefresh(t *testing.T) {
	f := newFixture(t)
	f.configured = false
	f.task(t, service.TaskFields{Title: "a"})
	captureLog(t)
	h := f.holdRefresh()
	queued := f.watchQueue()
	firstCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := f.startAsync(firstCtx, 2)
	h.waitUntilEntered(t)

	second := f.startAsync(context.Background(), 4)
	waitQueued(t, queued, second)
	cancel()

	if got := <-first; got.err == nil {
		t.Fatalf("first start = %+v, want the cancelled request to fail before its plan", got)
	}
	got := <-second
	if got.err != nil || got.day.Pace != 2 || got.plan.Version != 1 {
		t.Errorf("second start = %+v, want the first plan at the pace already chosen", got)
	}
	if h.calls != 1 {
		t.Errorf("refresh calls = %d, want only the cancelled start's", h.calls)
	}
}

func TestReplanDuringAStartsRefreshWaitsForTheStartsPlan(t *testing.T) {
	f := newFixture(t)
	task := f.task(t, service.TaskFields{Title: "Fix the login", Notes: "Story · To Do"})
	plan := map[string]any{"entries": []any{entry(task.ID, domain.TierShould)}, "opening": "hi"}
	f.model.replies = []any{plan, plan}
	h := f.holdRefresh()
	h.write = f.rewriteNotes(task, "Story · In Progress")
	queued := f.watchQueue()
	ctx := context.Background()
	start := f.startAsync(ctx, 3)
	h.waitUntilEntered(t)

	replan := f.replanAsync(ctx)
	waitQueued(t, queued, replan)
	close(h.release)

	gotStart, gotReplan := <-start, <-replan
	if gotStart.err != nil || gotReplan.err != nil {
		t.Fatalf("start = %+v, replan = %+v", gotStart, gotReplan)
	}
	if gotStart.plan.Version != 1 || gotReplan.plan.Version != 2 {
		t.Errorf("plan versions = %d then %d, want the start's plan first", gotStart.plan.Version, gotReplan.plan.Version)
	}
	if len(f.model.sent) != 2 {
		t.Fatalf("model requests = %d, want one for each plan", len(f.model.sent))
	}
	for i, req := range f.model.sent {
		if sys := system(req); !strings.Contains(sys, "Story · In Progress") || strings.Contains(sys, "Story · To Do") {
			t.Errorf("plan %d's prompt doesn't carry the refreshed notes:\n%s", i+1, sys)
		}
	}
}
