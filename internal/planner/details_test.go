package planner_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/jameynakama/whatnow/internal/domain"
	"github.com/jameynakama/whatnow/internal/integrations"
	"github.com/jameynakama/whatnow/internal/planner"
	"github.com/jameynakama/whatnow/internal/service"
)

const (
	unreachable = "Can't reach the ticket details address — is it running?"
	unavailable = "Ticket details aren't available just now."
)

// ticketLookup is a fake details lookup. It records the keys of each call.
type ticketLookup struct {
	calls   [][]string
	details map[string]string
	err     error
}

func (l *ticketLookup) lookup(_ context.Context, keys []string) (map[string]string, error) {
	l.calls = append(l.calls, append([]string(nil), keys...))
	return l.details, l.err
}

func (f *fixture) lookup(details map[string]string, err error) *ticketLookup {
	l := &ticketLookup{details: details, err: err}
	f.planner.SetTicketDetails(l.lookup)
	return l
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

func refs(labels ...string) []domain.Ref {
	out := []domain.Ref{}
	for _, l := range labels {
		out = append(out, domain.Ref{Label: l})
	}
	return out
}

// keysSent returns the keys that the one lookup of a chat turn receives.
func keysSent(t *testing.T, f *fixture, l *ticketLookup) []string {
	t.Helper()
	if _, err := f.planner.Situation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(l.calls) != 1 {
		t.Fatalf("lookup calls = %v, want one", l.calls)
	}
	return l.calls[0]
}

func TestDetailsKeysAreTrimmedFoldedAndInTaskOrder(t *testing.T) {
	f := newFixture(t)
	f.task(t, service.TaskFields{Title: "a", Refs: refs("  ACME-7 ")})
	f.task(t, service.TaskFields{Title: "b", Refs: refs(" acme-7 ", "  ", "design doc")})
	f.task(t, service.TaskFields{Title: "c", Refs: refs("ZED-1", "Acme-2", "zed-1")})
	l := f.lookup(nil, nil)

	want := []string{"ACME-7", "design doc", "ZED-1", "Acme-2"}
	if diff := cmp.Diff(want, keysSent(t, f, l)); diff != "" {
		t.Errorf("keys (-want +got):\n%s", diff)
	}
}

func TestDetailsKeysComeOnlyFromEligibleTasks(t *testing.T) {
	f := newFixture(t)
	done := f.task(t, service.TaskFields{Title: "done", Refs: refs("ACME-3")})
	f.task(t, service.TaskFields{Title: "later", Refs: refs("ACME-4"), NotBefore: date("2026-10-12")})
	f.task(t, service.TaskFields{Title: "now", Refs: refs("ACME-7")})
	f.finish(t, done)
	l := f.lookup(nil, nil)

	if diff := cmp.Diff([]string{"ACME-7"}, keysSent(t, f, l)); diff != "" {
		t.Errorf("keys (-want +got):\n%s", diff)
	}
}

func TestDetailsKeysStopAtFifty(t *testing.T) {
	f := newFixture(t)
	var want []string
	for i := 1; i <= 53; i++ {
		label := fmt.Sprintf("ACME-%d", i)
		f.task(t, service.TaskFields{Title: label, Refs: refs(label)})
		if i <= 50 {
			want = append(want, label)
		}
	}
	l := f.lookup(nil, nil)

	if diff := cmp.Diff(want, keysSent(t, f, l)); diff != "" {
		t.Errorf("keys (-want +got):\n%s", diff)
	}
}

func TestDetailsAreNotAskedForWhenNoEligibleTaskHasARef(t *testing.T) {
	f := newFixture(t)
	f.task(t, service.TaskFields{Title: "call the dentist"})
	f.task(t, service.TaskFields{Title: "blank ref", Refs: refs("   ")})
	l := f.lookup(map[string]string{"ACME-7": "x"}, nil)

	sit, err := f.planner.Situation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(l.calls) != 0 || strings.Contains(sit.Context, "- ticket") || strings.Contains(sit.Context, unavailable) {
		t.Errorf("calls %v, context:\n%s", l.calls, sit.Context)
	}
}

func TestDetailsFillEachTasksTicketLines(t *testing.T) {
	f := newFixture(t)
	f.task(t, service.TaskFields{Title: "fix the login", Refs: refs("ACME-7", "acme-7", "ACME-9", "ACME-5")})
	f.task(t, service.TaskFields{Title: "review the fix", Refs: refs("Acme-7")})
	f.task(t, service.TaskFields{Title: "no details", Refs: refs("ACME-5")})
	f.lookup(map[string]string{"ACME-7": "Story, In Progress. 3 of 8 tasks done.", "ACME-9": "Bug, Open"}, nil)

	sit, err := f.planner.Situation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := "#1 fix the login\n  - ticket ACME-7: Story, In Progress. 3 of 8 tasks done.\n  - ticket ACME-9: Bug, Open\n" +
		"#2 review the fix\n  - ticket Acme-7: Story, In Progress. 3 of 8 tasks done.\n" +
		"#3 no details\n"
	if !strings.Contains(sit.Context, want) || strings.Contains(sit.Context, unavailable) {
		t.Errorf("context:\n%s", sit.Context)
	}
}

func TestDetailsAreAskedOnceForEachAICall(t *testing.T) {
	f := newFixture(t)
	a := f.task(t, service.TaskFields{Title: "a", Refs: refs("ACME-7")})
	plan := map[string]any{"entries": []any{entry(a.ID, domain.TierShould)}, "opening": "hi"}
	f.model.replies = []any{plan, plan, pick(a.ID, "go"), map[string]any{"suggestions": []any{suggestion(a.ID, "roll_over", "")}}}
	l := f.lookup(map[string]string{"ACME-7": "Story, In Progress"}, nil)
	f.start(t, 3, "")
	ctx := context.Background()

	steps := []struct {
		name string
		run  func() error
		want int
	}{
		{"first replan", func() error { _, err := f.planner.Replan(ctx, domain.TriggerMorning, ""); return err }, 1},
		{"second replan", func() error { _, err := f.planner.Replan(ctx, domain.TriggerUser, "x"); return err }, 2},
		{"what now", func() error { _, err := f.planner.WhatNow(ctx, 0); return err }, 3},
		{"review with an unfinished task", func() error { _, err := f.planner.WrapReview(ctx); return err }, 4},
		{"chat situation", func() error { _, err := f.planner.Situation(ctx); return err }, 5},
		{"move by hand", func() error { _, err := f.planner.Move(ctx, a.ID, domain.TierMust); return err }, 5},
		{"today's list", func() error { _, err := f.planner.Today(ctx); return err }, 5},
	}
	for _, s := range steps {
		if err := s.run(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if len(l.calls) != s.want {
			t.Errorf("after %s: %d lookups, want %d", s.name, len(l.calls), s.want)
		}
	}
	if sys := system(f.model.sent[0]); !strings.Contains(sys, "  - ticket ACME-7: Story, In Progress\n") {
		t.Errorf("plan prompt:\n%s", sys)
	}
}

func TestDetailsAreNotAskedForWithoutAnAIProvider(t *testing.T) {
	f := newFixture(t)
	f.task(t, service.TaskFields{Title: "a", Refs: refs("ACME-7")})
	f.configured = false
	l := f.lookup(map[string]string{"ACME-7": "x"}, nil)
	f.start(t, 3, "")

	plan, err := f.planner.Replan(context.Background(), domain.TriggerMorning, "")
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Fallback || len(l.calls) != 0 {
		t.Errorf("fallback %v, lookups %v", plan.Fallback, l.calls)
	}
}

func TestDetailsAreNotAskedForWhenNoModelCallFollows(t *testing.T) {
	f := newFixture(t)
	a := f.task(t, service.TaskFields{Title: "a", Refs: refs("ACME-7")})
	l := f.lookup(map[string]string{"ACME-7": "x"}, nil)
	ctx := context.Background()

	if _, err := f.planner.WhatNow(ctx, a.ID); !errors.Is(err, planner.ErrNothingToDo) {
		t.Errorf("what now with only the passed task: err = %v, want ErrNothingToDo", err)
	}
	if _, err := f.planner.Replan(ctx, domain.TriggerEdit, "x"); !errors.Is(err, planner.ErrNoDay) {
		t.Errorf("replan before the day starts: err = %v, want ErrNoDay", err)
	}
	day := f.start(t, 3, "")
	if _, err := f.svc.WrapDay(ctx, day.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.planner.Replan(ctx, domain.TriggerEdit, "x"); !errors.Is(err, service.ErrConflict) {
		t.Errorf("replan of a wrapped day: err = %v, want ErrConflict", err)
	}
	if len(l.calls) != 0 {
		t.Errorf("lookups = %v, want none", l.calls)
	}
}

func TestDetailsAreNotAskedForWithoutALookup(t *testing.T) {
	f := newFixture(t)
	a := f.task(t, service.TaskFields{Title: "a", Refs: refs("ACME-7")})
	f.model.replies = []any{pick(a.ID, "go")}

	if got, err := f.planner.WhatNow(context.Background(), 0); err != nil || got.Fallback {
		t.Fatalf("pick %+v, err %v", got, err)
	}
	if sys := system(f.model.sent[0]); strings.Contains(sys, "- ticket") || strings.Contains(sys, unavailable) {
		t.Errorf("prompt:\n%s", sys)
	}
	if _, err := f.planner.TicketDetails(context.Background(), []string{"ACME-7"}); !errors.Is(err, integrations.ErrNoDetails) {
		t.Errorf("TicketDetails with no lookup: %v", err)
	}
}

func TestDetailsTicketDetailsPassesTheKeysToTheLookup(t *testing.T) {
	f := newFixture(t)
	l := f.lookup(map[string]string{"ACME-9": "Bug, Open"}, nil)

	got, err := f.planner.TicketDetails(context.Background(), []string{"ACME-9", "NOPE-1"})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]string{"ACME-9": "Bug, Open"}, got); diff != "" {
		t.Errorf("details (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([][]string{{"ACME-9", "NOPE-1"}}, l.calls); diff != "" {
		t.Errorf("calls (-want +got):\n%s", diff)
	}
}

func TestDetailsTicketDetailsLogsAFailedLookupButNotNoDetails(t *testing.T) {
	f := newFixture(t)
	logged := captureLog(t)

	f.lookup(nil, fmt.Errorf("wrapped: %w", integrations.ErrNoDetails))
	if _, err := f.planner.TicketDetails(context.Background(), []string{"ACME-7"}); !errors.Is(err, integrations.ErrNoDetails) {
		t.Errorf("err = %v", err)
	}
	if logged.Len() != 0 {
		t.Errorf("log: %s", logged)
	}

	f.lookup(nil, errors.New(unreachable))
	if _, err := f.planner.TicketDetails(context.Background(), []string{"ACME-7"}); err == nil || err.Error() != unreachable {
		t.Errorf("err = %v", err)
	}
	if !strings.Contains(logged.String(), "ticket details: "+unreachable) {
		t.Errorf("log: %s", logged)
	}
}

func TestDetailsNoDetailsErrorChangesNothing(t *testing.T) {
	f := newFixture(t)
	a := f.task(t, service.TaskFields{Title: "a", Refs: refs("ACME-7")})
	f.model.replies = []any{pick(a.ID, "go")}
	f.lookup(nil, fmt.Errorf("wrapped: %w", integrations.ErrNoDetails))
	logged := captureLog(t)

	if got, err := f.planner.WhatNow(context.Background(), 0); err != nil || got.Fallback {
		t.Fatalf("pick %+v, err %v", got, err)
	}
	if sys := system(f.model.sent[0]); strings.Contains(sys, "- ticket") || strings.Contains(sys, unavailable) {
		t.Errorf("prompt:\n%s", sys)
	}
	if logged.Len() != 0 {
		t.Errorf("log: %s", logged)
	}
}

func TestDetailsAFailedLookupStillLetsWhatNowReachTheModel(t *testing.T) {
	f := newFixture(t)
	a := f.task(t, service.TaskFields{Title: "a", Refs: refs("ACME-7")})
	f.model.replies = []any{pick(a.ID, "go")}
	f.lookup(nil, errors.New(unreachable))
	logged := captureLog(t)

	got, err := f.planner.WhatNow(context.Background(), 0)
	if err != nil || got.Fallback || got.TaskID != a.ID {
		t.Fatalf("pick %+v, err %v", got, err)
	}
	sys := system(f.model.sent[0])
	if !strings.Contains(sys, "\n"+unavailable+"\n") || strings.Contains(sys, "- ticket") {
		t.Errorf("prompt:\n%s", sys)
	}
	if !strings.Contains(logged.String(), "ticket details: "+unreachable) {
		t.Errorf("log: %s", logged)
	}
}

func TestDetailsAFailedLookupStillLetsTheChatReachTheModel(t *testing.T) {
	f := newFixture(t)
	f.task(t, service.TaskFields{Title: "a", Refs: refs("ACME-7")})
	f.lookup(nil, errors.New(unreachable))
	logged := captureLog(t)

	sit, err := f.planner.Situation(context.Background())
	if err != nil || sit.Model == nil {
		t.Fatalf("situation %+v, err %v", sit, err)
	}
	if !strings.Contains(sit.Context, "\n"+unavailable+"\n") || strings.Contains(sit.Context, "- ticket") {
		t.Errorf("context:\n%s", sit.Context)
	}
	if !strings.Contains(logged.String(), "ticket details: "+unreachable) {
		t.Errorf("log: %s", logged)
	}
}

func TestDetailsAFailedLookupStillLetsAReplanReachTheModel(t *testing.T) {
	f := newFixture(t)
	a := f.task(t, service.TaskFields{Title: "a", Refs: refs("ACME-7")})
	f.model.replies = []any{map[string]any{"entries": []any{entry(a.ID, domain.TierShould)}, "opening": "hi"}}
	f.lookup(nil, errors.New(unreachable))
	captureLog(t)
	f.start(t, 3, "")

	plan, err := f.planner.Replan(context.Background(), domain.TriggerMorning, "")
	if err != nil || plan.Fallback {
		t.Fatalf("plan %+v, err %v", plan, err)
	}
	if sys := system(f.model.sent[0]); !strings.Contains(sys, unavailable) || strings.Contains(sys, "- ticket") {
		t.Errorf("prompt:\n%s", sys)
	}
}
