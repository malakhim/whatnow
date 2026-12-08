package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/jameynakama/whatnow/internal/domain"
	"github.com/jameynakama/whatnow/internal/service"
)

func TestTicketRuleTitle(t *testing.T) {
	rec := func(title string) *service.TicketRecord { return &service.TicketRecord{Title: title} }
	tests := []struct {
		name, title string
		rec         *service.TicketRecord
		ticket      string
		want        string
		wantRec     string
	}{
		{"a title the user left alone", "Fix the login", rec("Fix the login"), "Fix the login on Safari",
			"Fix the login on Safari", "Fix the login on Safari"},
		{"a title the user changed", "Login bug (Sam)", rec("Fix the login"), "Fix the login on Safari",
			"Login bug (Sam)", "Fix the login"},
		{"a task never refreshed", "Fix FLEX1-666 login", nil, "Login fails on Safari",
			"Login fails on Safari", "Login fails on Safari"},
		{"a title already current", "Login fails on Safari", rec("Fix the login"), "Login fails on Safari",
			"Login fails on Safari", "Login fails on Safari"},
		{"whitespace around titles does not count", "Fix the login ", rec(" Fix the login"), "Login fails on Safari ",
			"Login fails on Safari", "Login fails on Safari"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotRec := service.TicketTitleRule(tt.title, tt.rec, tt.ticket)
			if got != tt.want || gotRec != tt.wantRec {
				t.Errorf("title, record = %q, %q; want %q, %q", got, gotRec, tt.want, tt.wantRec)
			}
		})
	}
}

func TestTicketRuleNotes(t *testing.T) {
	tests := []struct {
		name, notes, rec, ticket string
		want, wantRec            string
	}{
		{"notes the user left alone", "Story · To Do", "Story · To Do", "Story · In Progress",
			"Story · In Progress", "Story · In Progress"},
		{"the user's text above the ticket text", "Ask Sam first\n\nStory · To Do", "Story · To Do", "Story · In Progress",
			"Ask Sam first\n\nStory · In Progress", "Story · In Progress"},
		{"the first refresh adds the ticket text", "Ask Sam first", "", "Story · In Progress",
			"Ask Sam first\n\nStory · In Progress", "Story · In Progress"},
		{"the ticket text loses a line", "Story · To Do\n\nFix the login", "Story · To Do\n\nFix the login", "Fix the login",
			"Fix the login", "Fix the login"},
		{"the ticket's notes become empty", "Ask Sam first\n\nStory · To Do", "Story · To Do", "",
			"Ask Sam first\n\nStory · To Do", "Story · To Do"},
		{"the ticket's notes are only whitespace", "Ask Sam first\n\nStory · To Do", "Story · To Do", " \n",
			"Ask Sam first\n\nStory · To Do", "Story · To Do"},
		{"edited ticket text", "Story · To Do (blocked)", "Story · To Do", "Story · In Progress",
			"Story · To Do (blocked)", "Story · To Do"},
		{"text typed after the ticket text", "Story · To Do\nAsk Sam", "Story · To Do", "Story · In Progress",
			"Story · To Do\nAsk Sam", "Story · To Do"},
		{"notes already current", "Story · In Progress", "", "Story · In Progress",
			"Story · In Progress", "Story · In Progress"},
		{"notes already current under the user's text", "Ask Sam\n\nStory · In Progress", "", "Story · In Progress",
			"Ask Sam\n\nStory · In Progress", "Story · In Progress"},
		{"an undone refresh whose ticket text returned", "Story · To Do", "Story · In Progress", "Story · To Do",
			"Story · To Do", "Story · To Do"},
		{"no record, and the notes already end with the ticket text", "Story · To Do\n\nFix the login", "", "Fix the login",
			"Story · To Do\n\nFix the login", "Fix the login"},
		{"cleared notes", "", "Story · To Do", "Story · In Progress",
			"Story · In Progress", "Story · In Progress"},
		{"whitespace-only notes", " \n\n", "Story · To Do", "Story · In Progress",
			"Story · In Progress", "Story · In Progress"},
		{"empty notes and no record", "", "", "Story · In Progress",
			"Story · In Progress", "Story · In Progress"},
		{"trailing whitespace does not count", "Ask Sam\n\nStory · To Do\n\n", "Story · To Do\n", "Story · In Progress\n",
			"Ask Sam\n\nStory · In Progress", "Story · In Progress"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotRec := service.TicketNotesRule(tt.notes, tt.rec, tt.ticket)
			if got != tt.want || gotRec != tt.wantRec {
				t.Errorf("notes, record = %q, %q; want %q, %q", got, gotRec, tt.want, tt.wantRec)
			}
		})
	}
}

func ticketTask(t *testing.T, svc *service.Service, title, notes string) domain.Task {
	t.Helper()
	task, err := svc.CreateTask(context.Background(), newBatch(t, svc, domain.ActorUser), service.TaskFields{Title: title, Notes: notes})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func setRecord(t *testing.T, svc *service.Service, id int64, title, notes string) {
	t.Helper()
	if err := svc.SetTicketRecord(context.Background(), id, service.TicketRecord{Title: title, Notes: notes}); err != nil {
		t.Fatal(err)
	}
}

func refreshTickets(t *testing.T, svc *service.Service, tickets ...service.TicketText) int64 {
	t.Helper()
	batch, err := svc.RefreshTickets(context.Background(), tickets)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func getTask(t *testing.T, svc *service.Service, id int64) domain.Task {
	t.Helper()
	task, err := svc.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func recordOf(t *testing.T, svc *service.Service, id int64) *service.TicketRecord {
	t.Helper()
	rec, err := svc.TicketRecordOf(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func rowCount(t *testing.T, svc *service.Service, table string) int {
	t.Helper()
	var n int
	if err := svc.DB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// historyRows counts batches and activity from the table, not through LastUndoableBatch, which
// skips a batch that holds no activity.
func historyRows(t *testing.T, svc *service.Service) [2]int {
	t.Helper()
	return [2]int{rowCount(t, svc, "batches"), rowCount(t, svc, "activity")}
}

func wantSameHistory(t *testing.T, svc *service.Service, before [2]int) {
	t.Helper()
	if after := historyRows(t, svc); after != before {
		t.Errorf("batches, activity = %v, want %v: the refresh left history", after, before)
	}
}

func TestSetTicketRecordReplacesAndTrims(t *testing.T) {
	svc, _ := newService(t)
	task := ticketTask(t, svc, "Fix the login", "")

	if rec := recordOf(t, svc, task.ID); rec != nil {
		t.Fatalf("a new task has the record %+v", rec)
	}
	setRecord(t, svc, task.ID, "Fix the login ", "Story · To Do\n\n")
	setRecord(t, svc, task.ID, " Login fails", "Story · In Progress\n")

	want := &service.TicketRecord{Title: "Login fails", Notes: "Story · In Progress"}
	if diff := cmp.Diff(want, recordOf(t, svc, task.ID)); diff != "" {
		t.Errorf("record (-want +got):\n%s", diff)
	}
}

func TestSetTicketRecordRefusesAMissingTask(t *testing.T) {
	svc, _ := newService(t)
	err := svc.SetTicketRecord(context.Background(), 99, service.TicketRecord{Title: "x"})
	if !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestRefreshTicketsWithNothingNewOpensNoBatch(t *testing.T) {
	svc, clock := newService(t)
	recorded := ticketTask(t, svc, "Fix the login", "Story · To Do")
	setRecord(t, svc, recorded.ID, "Fix the login", "Story · To Do")
	// A task ticked before the refresh existed has no record, and its copy is current.
	legacy := ticketTask(t, svc, "Fix the cart", "Ask Sam\n\nStory · To Do")
	history := historyRows(t, svc)
	clock.advance(time.Hour)

	batch := refreshTickets(t, svc,
		service.TicketText{TaskID: recorded.ID, Title: "Fix the login", Notes: "Story · To Do"},
		service.TicketText{TaskID: legacy.ID, Title: "Fix the cart", Notes: "Story · To Do"})

	if batch != 0 {
		t.Errorf("batch = %d, want 0", batch)
	}
	for _, before := range []domain.Task{recorded, legacy} {
		if diff := cmp.Diff(before, getTask(t, svc, before.ID)); diff != "" {
			t.Errorf("task %d changed (-before +after):\n%s", before.ID, diff)
		}
	}
	wantSameHistory(t, svc, history)
	want := &service.TicketRecord{Title: "Fix the cart", Notes: "Story · To Do"}
	if diff := cmp.Diff(want, recordOf(t, svc, legacy.ID)); diff != "" {
		t.Errorf("legacy record (-want +got):\n%s", diff)
	}
}

func TestRefreshTicketsTwoTasksChangeInOneUserBatch(t *testing.T) {
	svc, clock := newService(t)
	ctx := context.Background()
	notesTask := ticketTask(t, svc, "Fix the login", "Ask Sam\n\nStory · To Do")
	setRecord(t, svc, notesTask.ID, "Fix the login", "Story · To Do")
	titleTask := ticketTask(t, svc, "Fix FLEX1-666 login", "")
	same := ticketTask(t, svc, "Fix the cart", "Story · To Do")
	setRecord(t, svc, same.ID, "Fix the cart", "Story · To Do")
	clock.advance(time.Hour)

	batch := refreshTickets(t, svc,
		service.TicketText{TaskID: notesTask.ID, Title: "Fix the login", Notes: "Story · In Progress"},
		service.TicketText{TaskID: titleTask.ID, Title: "Login fails on Safari", Notes: ""},
		service.TicketText{TaskID: same.ID, Title: "Fix the cart", Notes: "Story · To Do"})

	if batch == 0 {
		t.Fatal("batch = 0, want a batch")
	}
	acts, err := svc.BatchActivity(ctx, batch)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, a := range acts {
		ids = append(ids, a.EntityID)
	}
	if diff := cmp.Diff([]int64{notesTask.ID, titleTask.ID}, ids); diff != "" {
		t.Errorf("activity entities (-want +got):\n%s", diff)
	}
	if got, err := svc.LastUndoableBatch(ctx, domain.ActorUser, 0); err != nil || got != batch {
		t.Errorf("newest user batch = %d, %v; want %d", got, err, batch)
	}
	if _, err := svc.LastUndoableBatch(ctx, domain.ActorAgent, 0); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("the refresh is an agent batch that chat's undo could reverse: err = %v", err)
	}

	got := getTask(t, svc, notesTask.ID)
	if got.Title != "Fix the login" || got.Notes != "Ask Sam\n\nStory · In Progress" {
		t.Errorf("notes task = %q, %q", got.Title, got.Notes)
	}
	got = getTask(t, svc, titleTask.ID)
	if got.Title != "Login fails on Safari" || got.Notes != "" {
		t.Errorf("title task = %q, %q", got.Title, got.Notes)
	}
	if diff := cmp.Diff(same, getTask(t, svc, same.ID)); diff != "" {
		t.Errorf("unchanged task was written (-before +after):\n%s", diff)
	}
	if got, want := recordOf(t, svc, notesTask.ID), (&service.TicketRecord{Title: "Fix the login", Notes: "Story · In Progress"}); !cmp.Equal(got, want) {
		t.Errorf("notes task record = %+v, want %+v", got, want)
	}
}

func TestRefreshTicketsLeavesTasksThatAreNotOpen(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	done := ticketTask(t, svc, "Fix the login", "Story · To Do")
	dropped := ticketTask(t, svc, "Fix the cart", "Story · To Do")
	deleted := ticketTask(t, svc, "Fix the search", "Story · To Do")
	b := newBatch(t, svc, domain.ActorUser)
	if _, err := svc.SetTaskStatus(ctx, b, done.ID, domain.StatusDone); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetTaskStatus(ctx, b, dropped.ID, domain.StatusDropped); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTask(ctx, b, deleted.ID); err != nil {
		t.Fatal(err)
	}
	doneBefore, droppedBefore := getTask(t, svc, done.ID), getTask(t, svc, dropped.ID)
	history := historyRows(t, svc)

	batch := refreshTickets(t, svc,
		service.TicketText{TaskID: done.ID, Title: "Fix the login on Safari", Notes: "Story · In Progress"},
		service.TicketText{TaskID: dropped.ID, Title: "Fix the cart on Safari", Notes: "Story · In Progress"},
		service.TicketText{TaskID: deleted.ID, Title: "Fix the search on Safari", Notes: "Story · In Progress"},
		service.TicketText{TaskID: 999, Title: "A ticket with no task", Notes: "Story · In Progress"})

	if batch != 0 {
		t.Errorf("batch = %d, want 0", batch)
	}
	wantSameHistory(t, svc, history)
	if diff := cmp.Diff(doneBefore, getTask(t, svc, done.ID)); diff != "" {
		t.Errorf("done task changed (-before +after):\n%s", diff)
	}
	if diff := cmp.Diff(droppedBefore, getTask(t, svc, dropped.ID)); diff != "" {
		t.Errorf("dropped task changed (-before +after):\n%s", diff)
	}
	for _, id := range []int64{done.ID, dropped.ID, deleted.ID} {
		if rec := recordOf(t, svc, id); rec != nil {
			t.Errorf("task %d got the record %+v", id, rec)
		}
	}
}

func TestRefreshTicketsDecidesOnTheTaskAsItIsNow(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	task := ticketTask(t, svc, "Fix the login", "Story · To Do")
	setRecord(t, svc, task.ID, "Fix the login", "Story · To Do")
	other := ticketTask(t, svc, "Fix the cart", "Story · To Do")
	setRecord(t, svc, other.ID, "Fix the cart", "Story · To Do")

	// The caller listed these tasks before the feed answered, and the user edited them since.
	b := newBatch(t, svc, domain.ActorUser)
	if _, err := svc.UpdateTask(ctx, b, task.ID, service.TaskFields{Title: "Login bug (Sam)", Notes: "Story · To Do"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateTask(ctx, b, other.ID, service.TaskFields{Title: "Fix the cart", Notes: "Story · To Do\nAsk Sam"}); err != nil {
		t.Fatal(err)
	}
	history := historyRows(t, svc)

	batch := refreshTickets(t, svc,
		service.TicketText{TaskID: task.ID, Title: "Fix the login on Safari", Notes: "Story · To Do"},
		service.TicketText{TaskID: other.ID, Title: "Fix the cart", Notes: "Story · In Progress"})

	if batch != 0 {
		t.Errorf("batch = %d, want 0: the refresh overwrote an edit", batch)
	}
	wantSameHistory(t, svc, history)
	if got := getTask(t, svc, task.ID); got.Title != "Login bug (Sam)" {
		t.Errorf("title = %q, want the user's", got.Title)
	}
	if got := getTask(t, svc, other.ID); got.Notes != "Story · To Do\nAsk Sam" {
		t.Errorf("notes = %q, want the user's", got.Notes)
	}
	if rec := recordOf(t, svc, task.ID); rec.Title != "Fix the login" {
		t.Errorf("record title = %q, want it kept while the title is the user's", rec.Title)
	}
}

func TestRefreshTicketsFailsWholeOnATicketWithNoTitle(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	a, b := ticketTask(t, svc, "Fix the login", ""), ticketTask(t, svc, "Fix the cart", "")

	_, err := svc.RefreshTickets(ctx, []service.TicketText{
		{TaskID: a.ID, Title: "Fix the login on Safari"},
		{TaskID: b.ID, Title: " "},
	})

	if !errors.Is(err, service.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if got := getTask(t, svc, a.ID); got.Title != "Fix the login" {
		t.Errorf("title = %q, want the refresh to change nothing", got.Title)
	}
	if rec := recordOf(t, svc, a.ID); rec != nil {
		t.Errorf("record = %+v, want none", rec)
	}
}

func TestRefreshTicketsRollsBackEveryWriteWhenOneFails(t *testing.T) {
	svc, clock := newService(t)
	ctx := context.Background()
	a := ticketTask(t, svc, "Fix the login", "Ask Sam\n\nStory · To Do")
	setRecord(t, svc, a.ID, "Fix the login", "Story · To Do")
	b := ticketTask(t, svc, "Fix FLEX1-666 cart", "")
	// The second task's record is the last write of the transaction, after the first task's
	// batch, task, activity, and record are all written.
	trigger := fmt.Sprintf(`CREATE TRIGGER refuse_record BEFORE INSERT ON ticket_records WHEN NEW.task_id = %d
		BEGIN SELECT RAISE(ABORT, 'record refused'); END`, b.ID)
	if _, err := svc.DB().Exec(trigger); err != nil {
		t.Fatal(err)
	}
	counts := func() [3]int {
		return [3]int{rowCount(t, svc, "batches"), rowCount(t, svc, "activity"), rowCount(t, svc, "ticket_records")}
	}
	before := counts()
	clock.advance(time.Hour)

	batch, err := svc.RefreshTickets(ctx, []service.TicketText{
		{TaskID: a.ID, Title: "Fix the login", Notes: "Story · In Progress"},
		{TaskID: b.ID, Title: "Fix the cart", Notes: "Story · To Do"},
	})

	if err == nil || !strings.Contains(err.Error(), "record refused") {
		t.Fatalf("err = %v, want the refused record", err)
	}
	if batch != 0 {
		t.Errorf("batch = %d, want 0 after a failure", batch)
	}
	if after := counts(); after != before {
		t.Errorf("batches, activity, records = %v, want %v: part of the refresh was kept", after, before)
	}
	for _, task := range []domain.Task{a, b} {
		if diff := cmp.Diff(task, getTask(t, svc, task.ID)); diff != "" {
			t.Errorf("task %d changed (-before +after):\n%s", task.ID, diff)
		}
	}
	want := &service.TicketRecord{Title: "Fix the login", Notes: "Story · To Do"}
	if diff := cmp.Diff(want, recordOf(t, svc, a.ID)); diff != "" {
		t.Errorf("first task's record (-want +got):\n%s", diff)
	}
}

func TestRefreshTicketsIgnoresTrailingWhitespace(t *testing.T) {
	svc, clock := newService(t)
	recorded := ticketTask(t, svc, "Fix the login", "Ask Sam\n\nStory · To Do \n\n")
	setRecord(t, svc, recorded.ID, "Fix the login", "Story · To Do")
	legacy := ticketTask(t, svc, "Fix the cart", "Ask Sam\n\nStory · To Do\n")
	history := historyRows(t, svc)
	clock.advance(time.Hour)

	batch := refreshTickets(t, svc,
		service.TicketText{TaskID: recorded.ID, Title: "Fix the login ", Notes: "Story · To Do\n"},
		service.TicketText{TaskID: legacy.ID, Title: "Fix the cart\n", Notes: "Story · To Do \n\n"})

	if batch != 0 {
		t.Errorf("batch = %d, want 0", batch)
	}
	for _, before := range []domain.Task{recorded, legacy} {
		if diff := cmp.Diff(before, getTask(t, svc, before.ID)); diff != "" {
			t.Errorf("task %d changed (-before +after):\n%s", before.ID, diff)
		}
	}
	wantSameHistory(t, svc, history)
}
