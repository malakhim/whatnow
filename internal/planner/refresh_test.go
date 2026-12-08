package planner_test

import (
	"context"
	"errors"
	"strings"
	"testing"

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
