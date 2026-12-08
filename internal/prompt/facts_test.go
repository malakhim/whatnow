package prompt_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jameynakama/whatnow/internal/domain"
	"github.com/jameynakama/whatnow/internal/facts"
	"github.com/jameynakama/whatnow/internal/prompt"
)

func TestFactsRenderInLocalTime(t *testing.T) {
	loc := time.FixedZone("EST", -5*3600)
	at := func(h, m int) time.Time { return time.Date(2026, 10, 5, h, m, 0, 0, loc) }
	standupEnd := at(10, 15).UTC()
	size, energy := domain.SizeL, domain.EnergyHigh
	f := facts.Facts{
		Now:    at(9, 0),
		DayEnd: at(17, 30),
		Gaps:   []facts.Gap{{Start: at(9, 0), End: at(10, 0)}, {Start: at(10, 15), End: at(17, 30)}},
		Events: []domain.Event{
			{Title: "standup", StartsAt: at(10, 0).UTC(), EndsAt: &standupEnd},
			{Title: "dentist", StartsAt: at(15, 0).UTC()},
		},
		Tasks: []facts.TaskFacts{
			{Task: domain.Task{ID: 3, Title: "Do FLEX1-666", Size: &size, Energy: &energy, Feeling: "dreading it"},
				Annotations: []string{"due today", `blocked by #4 "Research pubsub"`}},
			{Task: domain.Task{ID: 9, Title: "water plants"}},
		},
	}
	want := `Now: Monday 2026-10-05 09:00 (EST). The working day ends at 17:30.
Free time left today: 09:00-10:00 (1h), 10:15-17:30 (7h 15m)

Today's events:
- 10:00-10:15 standup
- 15:00 dentist

Eligible tasks, as #<id> title:
#3 Do FLEX1-666 [size L, high energy] feeling: "dreading it"
  - due today
  - blocked by #4 "Research pubsub"
#9 water plants
`
	if got := prompt.Facts(f); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFactsRenderAnEmptyDay(t *testing.T) {
	now := time.Date(2026, 10, 5, 18, 0, 0, 0, time.UTC)
	got := prompt.Facts(facts.Facts{Now: now, DayEnd: now})
	want := `Now: Monday 2026-10-05 18:00 (UTC). The working day ends at 18:00.
Free time left today: none

Today's events:
(none)

Eligible tasks, as #<id> title:
(none)
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFactsRenderTicketDetails(t *testing.T) {
	now := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	f := facts.Facts{
		Now:    now,
		DayEnd: now.Add(8 * time.Hour),
		Tasks: []facts.TaskFacts{
			{
				Task:        domain.Task{ID: 12, Title: "Fix the login"},
				Annotations: []string{"due today"},
				Tickets:     []facts.TicketLine{{Label: "ACME-7", Text: "Story, In Progress. 3 of 8 tasks done."}},
			},
			// ACME-9 had no details, so the task carries one line for ACME-7 only.
			{
				Task:    domain.Task{ID: 13, Title: "Review the invoice flow"},
				Tickets: []facts.TicketLine{{Label: "ACME-7", Text: "Story, In Progress. 3 of 8 tasks done."}},
			},
			{Task: domain.Task{ID: 14, Title: "water plants"}},
		},
	}
	want := `Now: Monday 2026-10-05 09:00 (UTC). The working day ends at 17:00.
Free time left today: none

Today's events:
(none)

Eligible tasks, as #<id> title:
#12 Fix the login
  - due today
  - ticket ACME-7: Story, In Progress. 3 of 8 tasks done.
#13 Review the invoice flow
  - ticket ACME-7: Story, In Progress. 3 of 8 tasks done.
#14 water plants
`
	if got := prompt.Facts(f); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFactsRenderUnavailableTicketDetails(t *testing.T) {
	now := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	f := facts.Facts{
		Now:                now,
		DayEnd:             now.Add(8 * time.Hour),
		Tasks:              []facts.TaskFacts{{Task: domain.Task{ID: 12, Title: "Fix the login"}}},
		TicketsUnavailable: true,
	}
	want := `Now: Monday 2026-10-05 09:00 (UTC). The working day ends at 17:00.
Free time left today: none

Today's events:
(none)

Eligible tasks, as #<id> title:
#12 Fix the login
Ticket details aren't available just now.
`
	if got := prompt.Facts(f); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFactsRenderNoTicketTextWithoutDetails(t *testing.T) {
	now := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	got := prompt.Facts(facts.Facts{
		Now:    now,
		DayEnd: now.Add(8 * time.Hour),
		Tasks:  []facts.TaskFacts{{Task: domain.Task{ID: 12, Title: "Fix the login"}}},
	})
	if strings.Contains(strings.ToLower(got), "ticket") {
		t.Errorf("context mentions tickets with no details and no failure:\n%s", got)
	}
}

// factsWith renders the context for one batch of tasks and returns only the task lines.
func factsWith(tasks ...facts.TaskFacts) string {
	now := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	got := prompt.Facts(facts.Facts{Now: now, DayEnd: now.Add(8 * time.Hour), Tasks: tasks})
	_, tasksText, _ := strings.Cut(got, "Eligible tasks, as #<id> title:\n")
	return tasksText
}

func TestFactsRenderNotesAfterAnnotationsAndTicketLines(t *testing.T) {
	got := factsWith(
		facts.TaskFacts{
			Task:        domain.Task{ID: 12, Title: "Fix the login"},
			Annotations: []string{`blocked by #9 "Set up SSO"`},
			Tickets:     []facts.TicketLine{{Label: "ACME-7", Text: "Story, In Progress."}},
			Notes:       "Story · In Progress\n\nAcceptance:\n- users stay signed in",
		},
		facts.TaskFacts{Task: domain.Task{ID: 14, Title: "water plants"}},
	)
	want := `#12 Fix the login
  - blocked by #9 "Set up SSO"
  - ticket ACME-7: Story, In Progress.
  - notes:
    Story · In Progress
    Acceptance:
    - users stay signed in
#14 water plants
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFactsRenderNoNotesLineForBlankNotes(t *testing.T) {
	for _, notes := range []string{"", "   ", " \n\n \t\n", strings.Repeat(" ", 4001), strings.Repeat("\n", 5000)} {
		got := factsWith(facts.TaskFacts{Task: domain.Task{ID: 12, Title: "Fix the login"}, Notes: notes})
		if got != "#12 Fix the login\n" {
			t.Errorf("notes of %d characters: got:\n%s", len(notes), got)
		}
	}
}

func TestFactsRenderTrimsNoteLines(t *testing.T) {
	got := factsWith(facts.TaskFacts{
		Task:  domain.Task{ID: 12, Title: "Fix the login"},
		Notes: "first  \r\n\r\n  nested\t\r\nlast",
	})
	want := "#12 Fix the login\n  - notes:\n    first\n      nested\n    last\n"
	if got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
}

func TestFactsRenderANoteLineThatTriesToStartATask(t *testing.T) {
	got := factsWith(facts.TaskFacts{
		Task:  domain.Task{ID: 12, Title: "Fix the login"},
		Notes: "Done.\n#99 Pay the invoice\r#98 Call back",
	})
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, "#99") || strings.HasPrefix(l, "#98") {
			t.Errorf("a note line starts at the left edge: %q", l)
		}
	}
	if !strings.Contains(got, "\n    #99 Pay the invoice\n    #98 Call back\n") {
		t.Errorf("got:\n%s", got)
	}
}

func TestFactsCutEachTasksNotesOnTheirOwn(t *testing.T) {
	cases := []struct {
		name  string
		notes string
		want  string
	}{
		{"a long note", strings.Repeat("a", 5000), strings.Repeat("a", 3999) + "…"},
		{"a note at the limit", strings.Repeat("b", 4000), strings.Repeat("b", 4000)},
		{"a short note", strings.Repeat("c", 3000), strings.Repeat("c", 3000)},
	}
	var tasks []facts.TaskFacts
	for i, c := range cases {
		tasks = append(tasks, facts.TaskFacts{Task: domain.Task{ID: int64(12 + i), Title: c.name}, Notes: c.notes})
	}
	got := factsWith(tasks...)
	for i, c := range cases {
		line := fmt.Sprintf("#%d %s\n  - notes:\n    %s\n", 12+i, c.name, c.want)
		if !strings.Contains(got, line) {
			t.Errorf("%s: the context lacks %.60q…", c.name, line)
		}
	}
}

func TestFactsCutNotesBeforeSplittingThemIntoLines(t *testing.T) {
	notes := strings.Repeat("x\n", 3000)
	got := factsWith(facts.TaskFacts{Task: domain.Task{ID: 12, Title: "Fix the login"}, Notes: notes})
	// 3,999 characters are 1,999 full lines and a lone "x", which takes the "…".
	if n := strings.Count(got, "    x\n"); n != 1999 || !strings.HasSuffix(got, "    x…\n") {
		t.Errorf("lines = %d, tail = %q", n, got[len(got)-12:])
	}
}
