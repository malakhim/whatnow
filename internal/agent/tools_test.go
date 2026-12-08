package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jameynakama/whatnow/internal/domain"
	"github.com/jameynakama/whatnow/internal/integrations"
	"github.com/jameynakama/whatnow/internal/llm"
	"github.com/jameynakama/whatnow/internal/service"
)

func TestEveryToolIsOffered(t *testing.T) {
	f := newFixture(t, text("Hi."))
	f.send(t, "hi")
	var names []string
	for _, tl := range f.model.chats[0].Tools {
		names = append(names, tl.Name)
	}
	want := []string{"list_tasks", "create_task", "update_task", "complete_task", "drop_task", "push_task", "add_blocker",
		"remove_blocker", "create_event", "update_event", "delete_event", "replan", "what_now", "set_pace", "undo_last", "ticket_details"}
	if diff := cmp.Diff(want, names); diff != "" {
		t.Errorf("tools (-want +got):\n%s", diff)
	}
}

// results runs one round of tool calls and returns what the model got back.
func results(t *testing.T, f *fixture, cs ...llm.ToolCall) []llm.ToolResult {
	t.Helper()
	f.model.replies = append(f.model.replies, calls(cs...), text("ok"))
	f.send(t, "go")
	msgs := f.model.chats[len(f.model.chats)-1].Messages
	return msgs[len(msgs)-1].ToolResults
}

func TestUpdateTaskChangesOnlyTheNamedFields(t *testing.T) {
	f := newFixture(t)
	size := domain.SizeM
	task := f.task(t, service.TaskFields{Title: "Review FLEX1-420", Notes: "the auth bits", Size: &size,
		DueOn: date("2026-10-07"), Refs: []domain.Ref{{Label: "FLEX1-420"}}})

	got := results(t, f, call("c1", "update_task", map[string]any{"task_id": task.ID, "changes": []map[string]string{
		{"field": "due_on", "value": ""}, {"field": "feeling", "value": "dreading it"}}}))
	if got[0].IsError {
		t.Fatal(got[0].Content)
	}
	after, _ := f.svc.GetTask(context.Background(), task.ID)
	if after.DueOn != nil || after.Feeling != "dreading it" || after.Notes != "the auth bits" || after.Size == nil ||
		len(after.Refs) != 1 {
		t.Errorf("after = %+v", after)
	}

	got = results(t, f,
		call("c2", "update_task", map[string]any{"task_id": task.ID, "changes": []map[string]string{{"field": "status", "value": "done"}}}),
		call("c3", "update_task", map[string]any{"task_id": task.ID, "changes": []map[string]string{{"field": "size", "value": "XL"}}}))
	if !got[0].IsError || !strings.Contains(got[0].Content, `no field "status"`) || !got[1].IsError {
		t.Errorf("results = %+v", got)
	}
}

func TestListTasksCutsEachTasksNotes(t *testing.T) {
	f := newFixture(t)
	long := strings.Repeat("line\n\n", 1000)
	short := strings.Repeat("s", 300)
	a := f.task(t, service.TaskFields{Title: "Long notes", Notes: long})
	b := f.task(t, service.TaskFields{Title: "Short notes", Notes: short})

	got := results(t, f, call("c1", "list_tasks", map[string]any{"status": "open"}))
	if got[0].IsError {
		t.Fatal(got[0].Content)
	}
	var briefs []map[string]any
	if err := json.Unmarshal([]byte(got[0].Content), &briefs); err != nil {
		t.Fatal(err)
	}
	byID := map[int64]map[string]any{}
	for _, br := range briefs {
		byID[int64(br["id"].(float64))] = br
	}
	// The cut keeps the note's lines and blank lines.
	if wantLong := string([]rune(long)[:3999]) + "…"; byID[a.ID]["notes"] != wantLong || byID[a.ID]["notes_cut"] != true {
		t.Errorf("long task = %.80q…, notes_cut = %v", byID[a.ID]["notes"], byID[a.ID]["notes_cut"])
	}
	if _, marked := byID[b.ID]["notes_cut"]; byID[b.ID]["notes"] != short || marked {
		t.Errorf("short task = %v", byID[b.ID])
	}
}

func TestUpdateTaskRefusesToWriteBackACutNote(t *testing.T) {
	f := newFixture(t)
	long := strings.Repeat("a", 5000)
	cut := strings.Repeat("a", 3999) + "…"
	task := f.task(t, service.TaskFields{Title: "Fix the login", Notes: long})
	notes := func(value string) map[string]any {
		return map[string]any{"task_id": task.ID, "changes": []map[string]string{{"field": "notes", "value": value}}}
	}

	got := results(t, f, call("c1", "update_task", notes(cut+"\nAsk Sam")))
	if !got[0].IsError || !strings.Contains(got[0].Content, fmt.Sprintf("task #%d's notes were cut", task.ID)) {
		t.Errorf("result = %+v", got[0])
	}
	after, _ := f.svc.GetTask(context.Background(), task.ID)
	if after.Notes != long {
		t.Errorf("notes = %d characters, want the original %d", len(after.Notes), len(long))
	}

	// Other fields in a refused call stay as they were too.
	got = results(t, f, call("c2", "update_task", map[string]any{"task_id": task.ID, "changes": []map[string]string{
		{"field": "feeling", "value": "dreading it"}, {"field": "notes", "value": cut}}}))
	after, _ = f.svc.GetTask(context.Background(), task.ID)
	if !got[0].IsError || after.Feeling != "" {
		t.Errorf("result = %+v, feeling = %q", got[0], after.Feeling)
	}
}

func TestUpdateTaskRefusesToWriteBackACutNoteAsTheContextShowsIt(t *testing.T) {
	f := newFixture(t)
	// The AI context trims each line's trailing space and drops blank lines, so the excerpt a model
	// copies from it differs from the cut text in a tool result.
	long := strings.Repeat("ab  \r\n\r\n", 1000)
	task := f.task(t, service.TaskFields{Title: "Fix the login", Notes: long})
	cases := map[string]string{
		"trimmed":  strings.Repeat("ab\n", 500) + "…\nAsk Sam",
		"indented": "    " + strings.Repeat("ab\n    ", 500) + "…\n    Ask Sam",
	}

	for name, value := range cases {
		got := results(t, f, call("c-"+name, "update_task", map[string]any{"task_id": task.ID,
			"changes": []map[string]string{{"field": "notes", "value": value}}}))
		after, _ := f.svc.GetTask(context.Background(), task.ID)
		if !got[0].IsError || after.Notes != long {
			t.Errorf("%s: result = %+v, notes kept = %v", name, got[0], after.Notes == long)
		}
	}
}

func TestUpdateTaskAddsToNotesAtTheLimit(t *testing.T) {
	f := newFixture(t)
	whole := strings.Repeat("a", 4000)
	task := f.task(t, service.TaskFields{Title: "Fix the login", Notes: whole})

	got := results(t, f, call("c1", "update_task", map[string]any{"task_id": task.ID, "changes": []map[string]string{
		{"field": "notes", "value": whole + "\nAsk Sam"}}}))
	if got[0].IsError {
		t.Fatal(got[0].Content)
	}
	after, _ := f.svc.GetTask(context.Background(), task.ID)
	if after.Notes != whole+"\nAsk Sam" {
		t.Errorf("notes = %d characters, want the whole notes and the new line", len(after.Notes))
	}
}

func TestUpdateTaskReplacesACutNote(t *testing.T) {
	f := newFixture(t)
	task := f.task(t, service.TaskFields{Title: "Fix the login", Notes: strings.Repeat("a", 5000)})

	got := results(t, f, call("c1", "update_task", map[string]any{"task_id": task.ID, "changes": []map[string]string{
		{"field": "notes", "value": "Waiting on Sam"}}}))
	if got[0].IsError {
		t.Fatal(got[0].Content)
	}
	after, _ := f.svc.GetTask(context.Background(), task.ID)
	if after.Notes != "Waiting on Sam" {
		t.Errorf("notes = %q", after.Notes)
	}
}

func TestUpdateTaskLeavesALongNoteAloneWhenItsNotesAreNotChanged(t *testing.T) {
	f := newFixture(t)
	long := strings.Repeat("a", 5000)
	task := f.task(t, service.TaskFields{Title: "Fix the login", Notes: long})

	got := results(t, f, call("c1", "update_task", map[string]any{"task_id": task.ID, "changes": []map[string]string{
		{"field": "feeling", "value": "dreading it"}}}))
	if got[0].IsError {
		t.Fatal(got[0].Content)
	}
	after, _ := f.svc.GetTask(context.Background(), task.ID)
	if after.Notes != long || after.Feeling != "dreading it" {
		t.Errorf("after = %+v", after)
	}
}

func TestPushTaskCountsAndMustBeLater(t *testing.T) {
	f := newFixture(t)
	task := f.task(t, service.TaskFields{Title: "Clean the garage"})

	got := results(t, f,
		call("c1", "push_task", map[string]any{"task_id": task.ID, "until": string(today)}),
		call("c2", "push_task", map[string]any{"task_id": task.ID, "until": "2026-10-10"}))
	if !got[0].IsError || got[1].IsError {
		t.Errorf("results = %+v", got)
	}
	counts, _ := f.svc.PushCounts(context.Background())
	if counts[task.ID] != 1 {
		t.Errorf("pushes = %d, want 1", counts[task.ID])
	}
}

func TestBlockers(t *testing.T) {
	f := newFixture(t)
	a := f.task(t, service.TaskFields{Title: "Ship it"})
	b := f.task(t, service.TaskFields{Title: "Research pubsub"})
	pair := map[string]any{"task_id": a.ID, "blocked_by_id": b.ID}
	reversed := map[string]any{"task_id": b.ID, "blocked_by_id": a.ID}

	got := results(t, f, call("c1", "add_blocker", pair), call("c2", "add_blocker", reversed))
	if got[0].IsError || !got[1].IsError {
		t.Errorf("add: %+v", got)
	}
	got = results(t, f, call("c3", "remove_blocker", pair), call("c4", "remove_blocker", pair))
	if got[0].IsError || !got[1].IsError {
		t.Errorf("remove: %+v", got)
	}
}

func TestEventsUseLocalTime(t *testing.T) {
	f := newFixture(t)
	got := results(t, f, call("c1", "create_event", map[string]any{"title": "Dentist", "starts_at": "2026-10-07T15:00", "ends_at": ""}))
	if got[0].IsError {
		t.Fatal(got[0].Content)
	}
	var created struct {
		ID       int64  `json:"id"`
		StartsAt string `json:"starts_at"`
	}
	json.Unmarshal([]byte(got[0].Content), &created)
	e, _ := f.svc.GetEvent(context.Background(), created.ID)
	if !e.StartsAt.Equal(time.Date(2026, 10, 7, 20, 0, 0, 0, time.UTC)) || created.StartsAt != "2026-10-07T15:00" {
		t.Errorf("starts at %v, reported %s", e.StartsAt, created.StartsAt)
	}

	got = results(t, f,
		call("c2", "update_event", map[string]any{"event_id": e.ID, "changes": []map[string]string{{"field": "ends_at", "value": "2026-10-07T16:00"}}}),
		call("c3", "update_event", map[string]any{"event_id": e.ID, "changes": []map[string]string{{"field": "starts_at", "value": "3pm"}}}),
		call("c4", "update_event", map[string]any{"event_id": e.ID, "changes": []map[string]string{{"field": "starts_at", "value": ""}}}))
	if got[0].IsError || !strings.Contains(got[1].Content, "not YYYY-MM-DDTHH:MM") || !got[2].IsError {
		t.Errorf("updates = %+v", got)
	}
	e, _ = f.svc.GetEvent(context.Background(), e.ID)
	if e.EndsAt == nil || !e.EndsAt.Equal(time.Date(2026, 10, 7, 21, 0, 0, 0, time.UTC)) {
		t.Errorf("ends at %v", e.EndsAt)
	}

	got = results(t, f, call("c5", "delete_event", map[string]any{"event_id": e.ID}), call("c6", "delete_event", map[string]any{"event_id": e.ID}))
	if got[0].IsError || !got[1].IsError {
		t.Errorf("deletes = %+v", got)
	}
}

func TestPaceAndPlanningNeedAStartedDay(t *testing.T) {
	f := newFixture(t)
	f.task(t, service.TaskFields{Title: "Write the RFC", DueOn: date(string(today))})

	got := results(t, f,
		call("c1", "set_pace", map[string]any{"level": 2, "note": ""}),
		call("c2", "replan", map[string]any{"reason": "feeling rough"}))
	for _, r := range got {
		if !r.IsError || !strings.Contains(r.Content, "today hasn't started") {
			t.Errorf("result = %+v", r)
		}
	}

	if _, err := f.svc.StartDay(context.Background(), today, 3, ""); err != nil {
		t.Fatal(err)
	}
	f.model.completions = []any{map[string]any{"entries": []any{map[string]any{"task_id": 1, "rationale": "due", "tier": "must"}}, "opening": "Gently."}}
	got = results(t, f,
		call("c3", "set_pace", map[string]any{"level": 2, "note": "slept badly"}),
		call("c4", "replan", map[string]any{"reason": "feeling rough"}))
	if got[0].IsError || got[1].IsError {
		t.Fatalf("results = %+v", got)
	}
	day, _ := f.svc.GetDay(context.Background(), today)
	if day.Pace != 2 || day.MoodNote != "slept badly" {
		t.Errorf("day = %+v", day)
	}
	plan, _ := f.svc.LatestPlan(context.Background(), day.ID)
	if plan.Trigger != domain.TriggerAgent || plan.Reason != "feeling rough" || plan.Opening != "Gently." {
		t.Errorf("plan = %+v", plan)
	}
}

func TestWhatNow(t *testing.T) {
	f := newFixture(t)
	task := f.task(t, service.TaskFields{Title: "Water plants"})
	f.model.completions = []any{map[string]any{"task_id": task.ID, "reason": "quick win"}}

	got := results(t, f, call("c1", "what_now", map[string]any{}))
	if got[0].IsError || !strings.Contains(got[0].Content, "quick win") {
		t.Errorf("result = %+v", got[0])
	}
}

func TestUndoLastLeavesThisTurnAlone(t *testing.T) {
	f := newFixture(t)
	add := func(id, title string) llm.ToolCall {
		return call(id, "create_task", map[string]any{"title": title, "notes": "", "size": "", "energy": "", "feeling": "",
			"due_on": "", "not_before": ""})
	}
	results(t, f, add("c1", "From the last turn"))
	undone, unsub := f.hub.Subscribe("batch.undone")
	defer unsub()

	got := results(t, f, add("c2", "From this turn"), call("c3", "undo_last", map[string]any{}))
	if got[1].IsError {
		t.Fatal(got[1].Content)
	}

	var titles []string
	tasks, _ := f.svc.ListTasks(context.Background())
	for _, task := range tasks {
		titles = append(titles, task.Title)
	}
	if diff := cmp.Diff([]string{"From this turn"}, titles); diff != "" {
		t.Errorf("tasks (-want +got):\n%s", diff)
	}
	if len(drain(undone)) != 1 {
		t.Error("the undo wasn't published")
	}

	got = results(t, f, call("c4", "undo_last", map[string]any{}), call("c5", "undo_last", map[string]any{}))
	if got[0].IsError || !got[1].IsError {
		t.Errorf("undoing until nothing is left: %+v", got)
	}
}

func TestUndoLastCutsLongNotesInTheSnapshotsAndKeepsThemWholeInStorage(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	long := strings.Repeat("a", 5000)
	task := f.task(t, service.TaskFields{Title: "Fix the login", Notes: long})
	results(t, f, call("c1", "update_task", map[string]any{"task_id": task.ID, "changes": []map[string]string{
		{"field": "feeling", "value": "dreading it"}}}))
	batch, err := f.svc.LastUndoableBatch(ctx, domain.ActorAgent, 0)
	if err != nil {
		t.Fatal(err)
	}

	got := results(t, f, call("c2", "undo_last", map[string]any{}))
	if got[0].IsError {
		t.Fatal(got[0].Content)
	}

	var read struct {
		Undone []struct {
			Before, After map[string]any
		}
	}
	if err := json.Unmarshal([]byte(got[0].Content), &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Undone) != 1 {
		t.Fatalf("undone = %d changes, want 1", len(read.Undone))
	}
	wantCut := strings.Repeat("a", 3999) + "…"
	for side, snap := range map[string]map[string]any{"before": read.Undone[0].Before, "after": read.Undone[0].After} {
		if snap["notes"] != wantCut || snap["notes_cut"] != true {
			t.Errorf("%s notes = %.20q…, notes_cut = %v; want the cut and its mark", side, snap["notes"], snap["notes_cut"])
		}
	}
	acts, err := f.svc.BatchActivity(ctx, batch)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range acts {
		if !strings.Contains(string(a.Before), long) || !strings.Contains(string(a.After), long) {
			t.Errorf("stored activity %d lost the notes the undo restores from", a.ID)
		}
	}
	after, _ := f.svc.GetTask(ctx, task.ID)
	if after.Notes != long || after.Feeling != "" {
		t.Errorf("after the undo: notes = %d characters, feeling = %q", len(after.Notes), after.Feeling)
	}
}

// askDetails runs one ticket_details call and returns what the model got back and the chip.
func askDetails(t *testing.T, f *fixture, keys []string) (llm.ToolResult, domain.ToolUse) {
	t.Helper()
	f.model.replies = append(f.model.replies, calls(call("c1", "ticket_details", map[string]any{"keys": keys})), text("ok"))
	reply := f.send(t, "go")
	msgs := f.model.chats[len(f.model.chats)-1].Messages
	return msgs[len(msgs)-1].ToolResults[0], reply.Tools[0]
}

func TestTicketDetailsAsksForTheFoldedKeys(t *testing.T) {
	tests := []struct {
		name       string
		keys       []string
		wantAsked  []string
		wantResult string
		wantChip   string
	}{
		{"a key on no task", []string{"ACME-9"}, []string{"ACME-9"},
			`{"details":[{"key":"ACME-9","text":"Blocked on review"}],"none":[]}`, "Looked up ACME-9"},
		{"a lowercase key", []string{" acme-7 "}, []string{"acme-7"},
			`{"details":[{"key":"acme-7","text":"In review"}],"none":[]}`, "Looked up acme-7"},
		{"several keys, one unknown", []string{"ACME-7", " acme-7 ", "", "NOPE-1"}, []string{"ACME-7", "NOPE-1"},
			`{"details":[{"key":"ACME-7","text":"In review"}],"none":["NOPE-1"]}`, "Looked up 2 tickets"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			var asked [][]string
			f.planner.SetTicketDetails(func(_ context.Context, keys []string) (map[string]string, error) {
				asked = append(asked, keys)
				return map[string]string{"ACME-7": "In review", "ACME-9": "Blocked on review"}, nil
			})

			got, chip := askDetails(t, f, tt.keys)
			if diff := cmp.Diff([][]string{tt.wantAsked}, asked); diff != "" {
				t.Errorf("requests (-want +got):\n%s", diff)
			}
			if got.IsError || got.Content != tt.wantResult {
				t.Errorf("result = %+v, want %s", got, tt.wantResult)
			}
			if chip.Label != tt.wantChip || chip.Error != "" {
				t.Errorf("chip = %+v, want %q", chip, tt.wantChip)
			}
		})
	}
}

func TestTicketDetailsAcceptsFiftyDistinctKeys(t *testing.T) {
	f := newFixture(t)
	var want, raw []string
	for i := 1; i <= 50; i++ {
		key := fmt.Sprintf("ACME-%d", i)
		want = append(want, key)
		raw = append(raw, key)
	}
	// Blanks and repeats push the raw list past 50 without adding a distinct key.
	raw = append(raw, "", "  ", "acme-1", " ACME-50 ")
	var asked [][]string
	f.planner.SetTicketDetails(func(_ context.Context, keys []string) (map[string]string, error) {
		asked = append(asked, keys)
		return map[string]string{"ACME-1": "In review"}, nil
	})

	got, chip := askDetails(t, f, raw)
	if diff := cmp.Diff([][]string{want}, asked); diff != "" {
		t.Errorf("requests (-want +got):\n%s", diff)
	}
	var res struct {
		Details []struct{ Key, Text string }
		None    []string
	}
	if err := json.Unmarshal([]byte(got.Content), &res); err != nil || got.IsError {
		t.Fatalf("result = %+v, err = %v", got, err)
	}
	if len(res.Details) != 1 || res.Details[0].Key != "ACME-1" || len(res.None) != 49 {
		t.Errorf("result = %+v", res)
	}
	if chip.Label != "Looked up 50 tickets" || chip.Error != "" {
		t.Errorf("chip = %+v", chip)
	}
}

func TestTicketDetailsFailsBeforeAnyRequest(t *testing.T) {
	many := make([]string, 51)
	for i := range many {
		many[i] = fmt.Sprintf("ACME-%d", i+1)
	}
	notSetUp := "Ticket details aren't set up. Add a details address to the Ticket feed in settings."
	tests := []struct {
		name string
		// lookup is nil when no lookup is set.
		lookup func() (map[string]string, error)
		keys   []string
		// wantCalls is how many times the lookup runs. Keys that fail the checks never reach it.
		wantCalls int
		want      string
	}{
		{"no lookup is set", nil, []string{"ACME-7"}, 0, notSetUp},
		{"no integration answers", func() (map[string]string, error) { return nil, integrations.ErrNoDetails },
			[]string{"ACME-7"}, 1, notSetUp},
		{"no keys", func() (map[string]string, error) { return nil, nil }, []string{" "}, 0, "Name at least one ticket key"},
		{"too many keys", func() (map[string]string, error) { return nil, nil }, many, 0, "Ask for at most 50 ticket keys at once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			lookups := 0
			if tt.lookup != nil {
				f.planner.SetTicketDetails(func(context.Context, []string) (map[string]string, error) {
					lookups++
					return tt.lookup()
				})
			}

			got, chip := askDetails(t, f, tt.keys)
			if !got.IsError || got.Content != tt.want || chip.Error != tt.want || chip.Label != "ticket_details" {
				t.Errorf("result = %+v, chip = %+v, want %q", got, chip, tt.want)
			}
			if lookups != tt.wantCalls {
				t.Errorf("%d lookups, want %d", lookups, tt.wantCalls)
			}
		})
	}
}

func TestTicketDetailsReportsAFailedLookup(t *testing.T) {
	f := newFixture(t)
	sentence := "Can't reach the ticket details address — is it running?"
	f.planner.SetTicketDetails(func(context.Context, []string) (map[string]string, error) { return nil, errors.New(sentence) })
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	got, chip := askDetails(t, f, []string{"ACME-7"})
	if !got.IsError || got.Content != sentence || chip.Error != sentence {
		t.Errorf("result = %+v, chip = %+v, want %q", got, chip, sentence)
	}
	if !strings.Contains(logged.String(), "ticket details: "+sentence) {
		t.Errorf("log: %s", &logged)
	}
}
