package integrations_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/zalando/go-keyring"

	"github.com/jameynakama/whatnow/internal/domain"
	"github.com/jameynakama/whatnow/internal/integrations"
	"github.com/jameynakama/whatnow/internal/secrets"
	"github.com/jameynakama/whatnow/internal/service"
	"github.com/jameynakama/whatnow/internal/store"
	"github.com/jameynakama/whatnow/internal/stream"
)

var loc = time.FixedZone("UTC-5", -5*3600)

// now is 09:00 local on October 5th.
var now = time.Date(2026, 10, 5, 14, 0, 0, 0, time.UTC)

// fake is an integration with a list of calendars, each a name and a secret feed, and a secret
// token. Its sources come from feeds, by feed value; a missing feed fails.
type fake struct {
	feeds map[string][]integrations.Event
	// got is the config and window of the last pull.
	got      integrations.Config
	from, to time.Time
}

func (*fake) ID() string                { return "fake" }
func (*fake) Name() string              { return "Fake" }
func (*fake) Pulls() integrations.Pulls { return integrations.PullsEvents }
func (*fake) Fields() []integrations.Field {
	return []integrations.Field{
		{Key: "team", Label: "Team", Kind: integrations.Text},
		{Key: "token", Label: "Token", Kind: integrations.Secret},
		{Key: "calendars", Label: "Calendars", Kind: integrations.List, Required: true, Fields: []integrations.Field{
			{Key: "label", Label: "Name", Kind: integrations.Text, Required: true},
			{Key: "feed", Label: "Feed", Kind: integrations.Secret, Required: true},
		}},
	}
}

func (f *fake) Pull(_ context.Context, cfg integrations.Config, from, to time.Time) []integrations.Source {
	f.got, f.from, f.to = cfg, from, to
	var out []integrations.Source
	for _, row := range cfg.Lists["calendars"] {
		src := integrations.Source{Label: row.Values["label"]}
		events, ok := f.feeds[row.Values["feed"]]
		if ok {
			src.Events = events
		} else {
			src.Err = errors.New("couldn't reach it")
		}
		out = append(out, src)
	}
	return out
}

// board is a ticket integration with one required text field. Its pull returns tickets, or err.
type board struct {
	tickets []integrations.Ticket
	more    int
	err     error
	hint    string
	pulls   int
}

func (*board) ID() string                { return "board" }
func (*board) Name() string              { return "Board" }
func (*board) Pulls() integrations.Pulls { return integrations.PullsTickets }
func (*board) Pushable()                 {}
func (*board) Fields() []integrations.Field {
	return []integrations.Field{{Key: "jql", Label: "Search", Kind: integrations.Text, Required: true}}
}
func (b *board) Pull(context.Context, integrations.Config, time.Time, time.Time) []integrations.Source {
	b.pulls++
	return []integrations.Source{{Label: "Board", Tickets: b.tickets, More: b.more, Err: b.err, Hint: b.hint}}
}

// desk is a ticket integration the user's computer can't send to.
type desk struct{}

func (*desk) ID() string                   { return "desk" }
func (*desk) Name() string                 { return "Desk" }
func (*desk) Pulls() integrations.Pulls    { return integrations.PullsTickets }
func (*desk) Fields() []integrations.Field { return nil }
func (*desk) Pull(context.Context, integrations.Config, time.Time, time.Time) []integrations.Source {
	return nil
}

// listing is a ticket integration that can refresh, such as the Ticket feed. It needs no fields, so
// switching it on makes it ready. Its refresh lists tickets, or fails with err, and counts its calls.
// An empty id means "feed".
type listing struct {
	id      string
	tickets []integrations.Ticket
	err     error
	calls   int
}

func (l *listing) ID() string {
	if l.id == "" {
		return "feed"
	}
	return l.id
}
func (*listing) Name() string                 { return "Feed" }
func (*listing) Pulls() integrations.Pulls    { return integrations.PullsTickets }
func (*listing) Fields() []integrations.Field { return nil }
func (*listing) Pull(context.Context, integrations.Config, time.Time, time.Time) []integrations.Source {
	return nil
}
func (l *listing) Refresh(context.Context, integrations.Config) ([]integrations.Ticket, error) {
	l.calls++
	return l.tickets, l.err
}

func ticket(key string) integrations.Ticket {
	return integrations.Ticket{Key: key, Title: key + " do it", Notes: "notes for " + key, URL: "https://jira.test/browse/" + key}
}

type env struct {
	runner *integrations.Runner
	svc    *service.Service
	hub    *stream.Hub
	fake   *fake
	board  *board
	feed   *listing
	db     *sql.DB
}

func newEnv(t *testing.T) env {
	t.Helper()
	keyring.MockInit()
	return newEnvWith(t, func(*sql.DB) secrets.Store { return secrets.Keychain{} })
}

func newEnvWith(t *testing.T, vaultFor func(*sql.DB) secrets.Store, extra ...integrations.Integration) env {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	clock := func() time.Time { return now }
	svc := service.New(db, clock)
	hub := stream.NewHub()
	f := &fake{feeds: map[string][]integrations.Event{}}
	b := &board{}
	feed := &listing{}
	all := append([]integrations.Integration{f, b, &desk{}, feed}, extra...)
	return env{runner: integrations.NewRunner(db, svc, hub, loc, clock, vaultFor(db), all...), svc: svc, hub: hub, fake: f, board: b, feed: feed, db: db}
}

func at(hour int) time.Time { return time.Date(2026, 10, 5, hour, 0, 0, 0, loc) }

func event(key, series, title string, hour int) integrations.Event {
	return integrations.Event{Key: key, Series: series, Title: title, StartsAt: at(hour)}
}

// setUp saves calendars as name → feed, and turns the integration on.
func (e env) setUp(t *testing.T, calendars ...[2]string) integrations.View {
	t.Helper()
	var rows []integrations.RowUpdate
	for _, c := range calendars {
		rows = append(rows, integrations.RowUpdate{Values: map[string]string{"label": c[0], "feed": c[1]}})
	}
	if _, err := e.runner.Save(context.Background(), "fake", integrations.Update{Lists: map[string][]integrations.RowUpdate{"calendars": rows}}); err != nil {
		t.Fatal(err)
	}
	v, err := e.runner.SetEnabled(context.Background(), "fake", true)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (e env) pull(t *testing.T) integrations.PullResult {
	t.Helper()
	return e.pullFrom(t, "fake")
}

func (e env) pullFrom(t *testing.T, id string) integrations.PullResult {
	t.Helper()
	res, err := e.runner.Pull(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// pulled lists a result as "source: title, title" lines, or "source: error".
func pulled(res integrations.PullResult) []string {
	var out []string
	for _, s := range res.Sources {
		line := s.Label + ":"
		if s.Error != "" {
			line += " " + s.Error
		}
		for _, e := range s.Events {
			line += " " + e.Title
		}
		out = append(out, line)
	}
	return out
}

func (e env) today(t *testing.T) []string {
	t.Helper()
	events, err := e.svc.ListEvents(context.Background(), at(0), at(24))
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, ev := range events {
		titles = append(titles, ev.Title)
	}
	return titles
}

func TestViewShowsSecretsOnlyAsSet(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	v, err := e.runner.View(ctx, "fake")
	if err != nil {
		t.Fatal(err)
	}
	if v.Enabled || v.Ready || v.Secrets["token"] || len(v.Lists["calendars"]) != 0 {
		t.Errorf("fresh view = %+v", v)
	}

	v, err = e.runner.Save(ctx, "fake", integrations.Update{
		Values: map[string]string{"team": " Platform ", "token": "s3cret"},
		Lists: map[string][]integrations.RowUpdate{"calendars": {
			{Values: map[string]string{"label": "Work", "feed": "https://example.com/private.ics"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	row := v.Lists["calendars"][0]
	if v.Values["team"] != "Platform" || !v.Secrets["token"] || !v.Ready || v.Enabled {
		t.Errorf("view = %+v", v)
	}
	if row.ID == "" || row.Values["label"] != "Work" || !row.Secrets["feed"] {
		t.Errorf("row = %+v", row)
	}
	if _, ok := row.Values["feed"]; ok {
		t.Errorf("row values hold the secret: %+v", row.Values)
	}
}

func TestSaveKeepsABlankSecretAndRemovesARowsSecret(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	v := e.setUp(t, [2]string{"Work", "work-feed"}, [2]string{"Personal", "home-feed"})
	work, home := v.Lists["calendars"][0], v.Lists["calendars"][1]

	// Renaming Work with a blank feed keeps its feed. Personal is left out, so it goes.
	v, err := e.runner.Save(ctx, "fake", integrations.Update{Lists: map[string][]integrations.RowUpdate{"calendars": {
		{ID: work.ID, Values: map[string]string{"label": "Job"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Lists["calendars"]; len(got) != 1 || got[0].ID != work.ID || got[0].Values["label"] != "Job" || !got[0].Secrets["feed"] {
		t.Errorf("rows = %+v", got)
	}
	e.pull(t)
	if diff := cmp.Diff("work-feed", e.fake.got.Lists["calendars"][0].Values["feed"]); diff != "" {
		t.Errorf("feed (-want +got):\n%s", diff)
	}
	accts, err := e.runner.Secrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accts {
		if v, _ := keyring.Get("whatnow", a); v == "home-feed" {
			t.Errorf("removed row's feed is still in the keychain as %s", a)
		}
	}
	if _, err := keyring.Get("whatnow", "integration/fake/"+home.ID+"/feed"); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("removed row's feed: err = %v", err)
	}
}

func TestSaveRejectsBadInput(t *testing.T) {
	e := newEnv(t)
	cases := map[string]integrations.Update{
		"unknown field":      {Values: map[string]string{"nope": "x"}},
		"list as a value":    {Values: map[string]string{"calendars": "x"}},
		"unknown list":       {Lists: map[string][]integrations.RowUpdate{"team": {}}},
		"unknown row":        {Lists: map[string][]integrations.RowUpdate{"calendars": {{ID: "abc", Values: map[string]string{"label": "x", "feed": "y"}}}}},
		"unknown column":     {Lists: map[string][]integrations.RowUpdate{"calendars": {{Values: map[string]string{"label": "x", "feed": "y", "z": "1"}}}}},
		"new row, no secret": {Lists: map[string][]integrations.RowUpdate{"calendars": {{Values: map[string]string{"label": "Work"}}}}},
		"no name":            {Lists: map[string][]integrations.RowUpdate{"calendars": {{Values: map[string]string{"label": " ", "feed": "y"}}}}},
	}
	for name, u := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := e.runner.Save(context.Background(), "fake", u); !errors.Is(err, service.ErrInvalid) {
				t.Errorf("err = %v, want ErrInvalid", err)
			}
		})
	}
	if _, err := e.runner.Save(context.Background(), "nope", integrations.Update{}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("unknown integration: err = %v", err)
	}
}

func TestSaveKeepsEnabledAndSkipped(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.feeds["f"] = []integrations.Event{event("a|1", "a", "Blockout", 15)}
	v := e.setUp(t, [2]string{"Work", "f"})
	res := e.pull(t)
	if _, err := e.runner.Skip(ctx, "fake", integrations.Skip{Key: "a", Title: "Blockout"}, res.Sources[0].Events[0].ID); err != nil {
		t.Fatal(err)
	}

	v, err := e.runner.Save(ctx, "fake", integrations.Update{Lists: map[string][]integrations.RowUpdate{"calendars": {
		{ID: v.Lists["calendars"][0].ID, Values: map[string]string{"label": "Job"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Enabled || len(v.Skipped) != 1 {
		t.Errorf("view = %+v", v)
	}
}

func TestPullNeedsTheIntegrationOn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.runner.Pull(ctx, "fake"); !errors.Is(err, service.ErrConflict) {
		t.Errorf("not set up: err = %v", err)
	}
	e.setUp(t, [2]string{"Work", "f"})
	if _, err := e.runner.SetEnabled(ctx, "fake", false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.runner.Pull(ctx, "fake"); !errors.Is(err, service.ErrConflict) {
		t.Errorf("off: err = %v", err)
	}
	if _, err := e.runner.Pull(ctx, "nope"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("unknown: err = %v", err)
	}
}

func TestPullBringsInTodayBySource(t *testing.T) {
	e := newEnv(t)
	e.fake.feeds["work"] = []integrations.Event{event("s|9", "s", "Standup", 9), event("shared", "", "All hands", 11)}
	e.fake.feeds["home"] = []integrations.Event{event("shared", "", "All hands", 11), event("d", "", "Dentist", 17)}
	e.setUp(t, [2]string{"Work", "work"}, [2]string{"Personal", "home"})
	msgs, unsubscribe := e.hub.Subscribe("batch.applied")
	defer unsubscribe()

	res := e.pull(t)

	if diff := cmp.Diff([]string{"Work: Standup All hands", "Personal: Dentist"}, pulled(res)); diff != "" {
		t.Errorf("result (-want +got):\n%s", diff)
	}
	if got := res.Sources[0].Events[0]; got.ID == 0 || got.Series != "s" {
		t.Errorf("standup = %+v", got)
	}
	if !e.fake.from.Equal(at(0)) || !e.fake.to.Equal(at(24)) {
		t.Errorf("window = %v to %v", e.fake.from, e.fake.to)
	}
	if diff := cmp.Diff([]string{"Standup", "All hands", "Dentist"}, e.today(t)); diff != "" {
		t.Errorf("today (-want +got):\n%s", diff)
	}
	select {
	case m := <-msgs:
		if b := m.Data.(stream.BatchApplied); b.BatchID != res.BatchID || len(b.Activity) != 3 {
			t.Errorf("published = %+v", b)
		}
	default:
		t.Error("the pull wasn't announced")
	}
}

func TestAFailedSourceRemovesNothing(t *testing.T) {
	e := newEnv(t)
	e.fake.feeds["work"] = []integrations.Event{event("s|9", "s", "Standup", 9)}
	e.fake.feeds["home"] = []integrations.Event{event("d", "", "Dentist", 17)}
	e.setUp(t, [2]string{"Work", "work"}, [2]string{"Personal", "home"})
	e.pull(t)

	delete(e.fake.feeds, "home")
	res := e.pull(t)

	if diff := cmp.Diff([]string{"Work: Standup", "Personal: couldn't reach it"}, pulled(res)); diff != "" {
		t.Errorf("result (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"Standup", "Dentist"}, e.today(t)); diff != "" {
		t.Errorf("today (-want +got):\n%s", diff)
	}
}

func TestSkipRemovesTodayAndKeepsTheSeriesOut(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.feeds["work"] = []integrations.Event{event("b|15", "b", "Blockout", 15), event("s|9", "s", "Standup", 9)}
	e.setUp(t, [2]string{"Work", "work"})
	res := e.pull(t)
	blockout := res.Sources[0].Events[0]

	batch, err := e.runner.Skip(ctx, "fake", integrations.Skip{Key: blockout.Series, Title: " Blockout "}, blockout.ID)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"Standup"}, e.today(t)); diff != "" {
		t.Errorf("today after skip (-want +got):\n%s", diff)
	}

	// Tomorrow's occurrence has a new key but the same series, so it stays out too.
	e.fake.feeds["work"] = []integrations.Event{event("b|15-2", "b", "Blockout", 16), event("s|9", "s", "Standup", 9)}
	if diff := cmp.Diff([]string{"Work: Standup"}, pulled(e.pull(t))); diff != "" {
		t.Errorf("pull after skip (-want +got):\n%s", diff)
	}

	// Undoing the skip brings back today's occurrence; the series stays skipped.
	if err := e.svc.Undo(ctx, batch); err != nil {
		t.Fatal(err)
	}
	v, err := e.runner.View(ctx, "fake")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]integrations.Skip{{Key: "b", Title: "Blockout"}}, v.Skipped); diff != "" {
		t.Errorf("skipped (-want +got):\n%s", diff)
	}

	v, err = e.runner.Unskip(ctx, "fake", "b")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Skipped) != 0 {
		t.Errorf("after unskip = %+v", v.Skipped)
	}
	if diff := cmp.Diff([]string{"Work: Blockout Standup"}, pulled(e.pull(t))); diff != "" {
		t.Errorf("pull after unskip (-want +got):\n%s", diff)
	}
}

func TestSkipNeedsAKeyAndALiveEvent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.runner.Skip(ctx, "fake", integrations.Skip{Key: " "}, 1); !errors.Is(err, service.ErrInvalid) {
		t.Errorf("blank key: err = %v", err)
	}
	if _, err := e.runner.Skip(ctx, "fake", integrations.Skip{Key: "b"}, 99); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("missing event: err = %v", err)
	}
	if v, _ := e.runner.View(ctx, "fake"); len(v.Skipped) != 0 {
		t.Errorf("a failed skip was saved: %+v", v.Skipped)
	}
}

func TestRunnerKeepsSecretsInItsStore(t *testing.T) {
	keyring.MockInit()
	ctx := context.Background()
	var vault secrets.Store
	e := newEnvWith(t, func(db *sql.DB) secrets.Store {
		vault = secrets.NewSealed(db, [32]byte{1})
		return vault
	})
	if _, err := e.runner.Save(ctx, "fake", integrations.Update{Values: map[string]string{"token": "t0k"}}); err != nil {
		t.Fatal(err)
	}
	got, err := vault.Get(ctx, "integration/fake/token")
	if err != nil || got != "t0k" {
		t.Errorf("store has %q, %v; want the token", got, err)
	}
	if v, err := (secrets.Keychain{}).Get(ctx, "integration/fake/token"); err != nil || v != "" {
		t.Errorf("keychain has %q, %v; want nothing", v, err)
	}
}

func TestSecretsNamesEverySavedSecret(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	v := e.setUp(t, [2]string{"Work", "f"})
	accts, err := e.runner.Secrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"integration/fake/token", "integration/fake/" + v.Lists["calendars"][0].ID + "/feed"}
	if diff := cmp.Diff(want, accts); diff != "" {
		t.Errorf("secrets (-want +got):\n%s", diff)
	}
	if err := e.runner.DeleteSecrets(ctx, accts); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.runner.View(ctx, "fake"); v.Lists["calendars"][0].Secrets["feed"] {
		t.Error("the feed is still set")
	}
}

func TestBringingASeriesBackRestoresTodayOnTheNextPull(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.feeds["work"] = []integrations.Event{event("b|15", "b", "Blockout", 15), event("s|9", "s", "Standup", 9)}
	e.setUp(t, [2]string{"Work", "work"})
	blockout := e.pull(t).Sources[0].Events[0]
	if _, err := e.runner.Skip(ctx, "fake", integrations.Skip{Key: "b", Title: "Blockout"}, blockout.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.runner.Unskip(ctx, "fake", "b"); err != nil {
		t.Fatal(err)
	}

	if diff := cmp.Diff([]string{"Work: Blockout Standup"}, pulled(e.pull(t))); diff != "" {
		t.Errorf("pull after bring back (-want +got):\n%s", diff)
	}
}

// setUpBoard saves the board's search and turns it on.
func (e env) setUpBoard(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if _, err := e.runner.Save(ctx, "board", integrations.Update{Values: map[string]string{"jql": "project = X"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.runner.SetEnabled(ctx, "board", true); err != nil {
		t.Fatal(err)
	}
}

// offered lists the keys of a ticket pull.
func offered(res integrations.PullResult) []string {
	var keys []string
	for _, s := range res.Sources {
		for _, tk := range s.Tickets {
			keys = append(keys, tk.Key)
		}
	}
	return keys
}

// task makes a task with the given ref labels, done or not.
func (e env) task(t *testing.T, title string, done bool, refs ...string) domain.Task {
	t.Helper()
	ctx := context.Background()
	batch, err := e.svc.NewBatch(ctx, domain.ActorUser)
	if err != nil {
		t.Fatal(err)
	}
	var rs []domain.Ref
	for _, r := range refs {
		rs = append(rs, domain.Ref{Label: r})
	}
	tk, err := e.svc.CreateTask(ctx, batch, service.TaskFields{Title: title, Refs: rs})
	if err != nil {
		t.Fatal(err)
	}
	if done {
		if tk, err = e.svc.SetTaskStatus(ctx, batch, tk.ID, domain.StatusDone); err != nil {
			t.Fatal(err)
		}
	}
	return tk
}

// lastBatch is the newest batch's ID, or 0.
func (e env) lastBatch(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := e.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM batches`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestViewsSayWhatEachIntegrationPulls(t *testing.T) {
	e := newEnv(t)
	views, err := e.runner.Views(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]integrations.Pulls{}
	for _, v := range views {
		got[v.ID] = v.Pulls
	}
	if diff := cmp.Diff(map[string]integrations.Pulls{"fake": "events", "board": "tickets", "desk": "tickets", "feed": "tickets"}, got); diff != "" {
		t.Errorf("pulls (-want +got):\n%s", diff)
	}
}

func TestATicketPullOffersWhatIsntOnTheListAndWritesNothing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.setUpBoard(t)
	e.task(t, "typed in a dump", false, "flex1-1")
	e.task(t, "finished", true, "FLEX1-2")
	gone := e.task(t, "deleted", false, "FLEX1-3")
	batch, err := e.svc.NewBatch(ctx, domain.ActorUser)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteTask(ctx, batch, gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.runner.Skip(ctx, "board", integrations.Skip{Key: "FLEX1-4", Title: "nope"}, 0); err != nil {
		t.Fatal(err)
	}
	e.board.tickets = []integrations.Ticket{ticket("FLEX1-1"), ticket("FLEX1-2"), ticket("FLEX1-3"), ticket("FLEX1-4"), ticket("FLEX1-5")}
	e.board.more = 12
	before := e.lastBatch(t)

	res := e.pullFrom(t, "board")

	if diff := cmp.Diff([]string{"FLEX1-3", "FLEX1-5"}, offered(res)); diff != "" {
		t.Errorf("offered (-want +got):\n%s", diff)
	}
	if res.BatchID != 0 || res.Sources[0].More != 12 || res.Sources[0].Events == nil {
		t.Errorf("result = %+v", res)
	}
	if e.lastBatch(t) != before {
		t.Error("a ticket pull opened a batch")
	}
}

func TestATicketPullCarriesItsError(t *testing.T) {
	e := newEnv(t)
	e.setUpBoard(t)
	e.board.err = errors.New("Jira rejected the token")
	res := e.pullFrom(t, "board")
	if res.Sources[0].Error != "Jira rejected the token" || res.Sources[0].Tickets == nil {
		t.Errorf("result = %+v", res)
	}
}

func TestAddMakesTasksInOneBatchThatOneUndoRemoves(t *testing.T) {
	e := newEnv(t)
	e.setUpBoard(t)
	ctx := context.Background()
	e.task(t, "already", false, "FLEX1-1")

	batch, tasks, err := e.runner.Add(ctx, "board", []integrations.Ticket{ticket("FLEX1-1"), ticket("FLEX1-2"), ticket("FLEX1-2"), ticket("FLEX1-3")})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 || batch == 0 {
		t.Fatalf("batch %d, tasks %+v", batch, tasks)
	}
	got := tasks[0]
	want := domain.Ref{Label: "FLEX1-2", URL: "https://jira.test/browse/FLEX1-2"}
	if got.Title != "FLEX1-2 do it" || got.Notes != "notes for FLEX1-2" || len(got.Refs) != 1 || got.Refs[0] != want ||
		got.Size != nil || got.Energy != nil || got.CreatedBy != domain.ActorUser {
		t.Errorf("task = %+v", got)
	}

	if _, tasks, err = e.runner.Add(ctx, "board", []integrations.Ticket{ticket("FLEX1-2")}); err != nil || len(tasks) != 0 {
		t.Errorf("adding again: tasks %+v, err %v", tasks, err)
	}

	if err := e.svc.Undo(ctx, batch); err != nil {
		t.Fatal(err)
	}
	all, err := e.svc.ListTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Errorf("after undo, tasks = %+v", all)
	}
}

func TestAddNeedsTheIntegrationOnAndAKeyAndTitle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, _, err := e.runner.Add(ctx, "board", []integrations.Ticket{ticket("FLEX1-1")}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("off: err = %v", err)
	}
	e.setUpBoard(t)
	if _, _, err := e.runner.Add(ctx, "board", []integrations.Ticket{{Key: " ", Title: "x"}}); !errors.Is(err, service.ErrInvalid) {
		t.Errorf("no key: err = %v", err)
	}
	if _, _, err := e.runner.Add(ctx, "board", []integrations.Ticket{{Key: "FLEX1-1", Title: ""}}); !errors.Is(err, service.ErrInvalid) {
		t.Errorf("no title: err = %v", err)
	}
}

func TestSkippingATicketRemovesNoEvent(t *testing.T) {
	e := newEnv(t)
	before := e.lastBatch(t)
	batch, err := e.runner.Skip(context.Background(), "board", integrations.Skip{Key: "FLEX1-9", Title: "FLEX1-9 never"}, 0)
	if err != nil || batch != 0 || e.lastBatch(t) != before {
		t.Errorf("batch %d, err %v", batch, err)
	}
	v, err := e.runner.View(context.Background(), "board")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]integrations.Skip{{Key: "FLEX1-9", Title: "FLEX1-9 never"}}, v.Skipped); diff != "" {
		t.Errorf("skipped (-want +got):\n%s", diff)
	}
}

func TestARereviewComesBackPastADoneTaskButNotAnOpenOne(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.setUpBoard(t)
	e.task(t, "reviewed once", true, "acme/search#1")
	e.task(t, "reviewing now", false, "acme/search#2")
	e.task(t, "reviewed, not asked again", true, "acme/search#3")
	again := func(key string) integrations.Ticket {
		tk := ticket(key)
		tk.Rereview = true
		return tk
	}
	e.board.tickets = []integrations.Ticket{again("acme/search#1"), again("acme/search#2"), ticket("acme/search#3")}

	if diff := cmp.Diff([]string{"acme/search#1"}, offered(e.pullFrom(t, "board"))); diff != "" {
		t.Errorf("offered (-want +got):\n%s", diff)
	}

	_, tasks, err := e.runner.Add(ctx, "board", e.board.tickets)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Refs[0].Label != "acme/search#1" {
		t.Errorf("added %+v", tasks)
	}
	if _, tasks, err = e.runner.Add(ctx, "board", e.board.tickets); err != nil || len(tasks) != 0 {
		t.Errorf("adding again: tasks %+v, err %v", tasks, err)
	}
}

func TestViewPushable(t *testing.T) {
	e := newEnv(t)
	for id, want := range map[string]bool{"board": true, "desk": false, "fake": false} {
		v, err := e.runner.View(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if v.Pushable != want {
			t.Errorf("%s pushable = %v, want %v", id, v.Pushable, want)
		}
	}
}

// lookup is an integration that answers ticket details. It needs a secret address, and records
// the config and keys of its last call.
type lookup struct {
	id      string
	answer  map[string]string
	err     error
	calls   int
	gotCfg  integrations.Config
	gotKeys []string
}

func (l *lookup) ID() string              { return l.id }
func (l *lookup) Name() string            { return "Lookup " + l.id }
func (*lookup) Pulls() integrations.Pulls { return integrations.PullsTickets }
func (*lookup) Fields() []integrations.Field {
	return []integrations.Field{{Key: "address", Label: "Address", Kind: integrations.Secret, Required: true}}
}
func (*lookup) Pull(context.Context, integrations.Config, time.Time, time.Time) []integrations.Source {
	return nil
}
func (l *lookup) Details(_ context.Context, cfg integrations.Config, keys []string) (map[string]string, error) {
	l.calls++
	l.gotCfg, l.gotKeys = cfg, keys
	return l.answer, l.err
}

// detailsRunner builds a runner over the lookups alone, with the board that can't answer details.
func detailsRunner(t *testing.T, lookups ...*lookup) *integrations.Runner {
	t.Helper()
	keyring.MockInit()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	clock := func() time.Time { return now }
	all := []integrations.Integration{&board{}}
	for _, l := range lookups {
		all = append(all, l)
	}
	return integrations.NewRunner(db, service.New(db, clock), stream.NewHub(), loc, clock, secrets.Keychain{}, all...)
}

// turnOn saves the lookup's address and enables it.
func turnOn(t *testing.T, r *integrations.Runner, id, address string) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.Save(ctx, id, integrations.Update{Values: map[string]string{"address": address}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetEnabled(ctx, id, true); err != nil {
		t.Fatal(err)
	}
}

func TestTicketDetailsNeedAnIntegrationThatIsOnAndReady(t *testing.T) {
	ctx := context.Background()
	l := &lookup{id: "lookup", answer: map[string]string{"ABC-1": "In review"}}
	r := detailsRunner(t, l)

	if _, err := r.TicketDetails(ctx, []string{"ABC-1"}); !errors.Is(err, integrations.ErrNoDetails) {
		t.Errorf("not set up: err = %v", err)
	}
	if _, err := r.SetEnabled(ctx, "lookup", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.TicketDetails(ctx, []string{"ABC-1"}); !errors.Is(err, integrations.ErrNoDetails) {
		t.Errorf("on but not ready: err = %v", err)
	}
	turnOn(t, r, "lookup", "http://lifelog.test/details")
	if _, err := r.SetEnabled(ctx, "lookup", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.TicketDetails(ctx, []string{"ABC-1"}); !errors.Is(err, integrations.ErrNoDetails) {
		t.Errorf("ready but off: err = %v", err)
	}
	if l.calls != 0 {
		t.Errorf("Details called %d times for an integration that was off or not ready", l.calls)
	}
}

func TestTicketDetailsAreNoneWhenNoIntegrationCanAnswer(t *testing.T) {
	e := newEnv(t)
	e.setUpBoard(t)
	if _, err := e.runner.TicketDetails(context.Background(), []string{"ABC-1"}); !errors.Is(err, integrations.ErrNoDetails) {
		t.Errorf("err = %v", err)
	}
}

func TestTicketDetailsReachAnIntegrationThatIsOnWithItsSecrets(t *testing.T) {
	l := &lookup{id: "lookup", answer: map[string]string{"ABC-1": "In review"}}
	r := detailsRunner(t, l)
	turnOn(t, r, "lookup", "http://lifelog.test/details")

	got, err := r.TicketDetails(context.Background(), []string{"ABC-1", "ABC-2"})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]string{"ABC-1": "In review"}, got); diff != "" {
		t.Errorf("details (-want +got):\n%s", diff)
	}
	if l.calls != 1 || l.gotCfg.Values["address"] != "http://lifelog.test/details" {
		t.Errorf("calls = %d, config = %+v", l.calls, l.gotCfg)
	}
	if diff := cmp.Diff([]string{"ABC-1", "ABC-2"}, l.gotKeys); diff != "" {
		t.Errorf("keys (-want +got):\n%s", diff)
	}
}

func TestTicketDetailsPassOnToTheNextIntegrationWhenOneHasNoAddressButFailOnAnyOtherError(t *testing.T) {
	ctx := context.Background()
	skip := &lookup{id: "first", err: integrations.ErrNoDetails}
	next := &lookup{id: "second", answer: map[string]string{"ABC-1": "Done"}}
	r := detailsRunner(t, skip, next)
	turnOn(t, r, "first", "a")
	turnOn(t, r, "second", "b")

	got, err := r.TicketDetails(ctx, []string{"ABC-1"})
	if err != nil || got["ABC-1"] != "Done" || skip.calls != 1 || next.calls != 1 {
		t.Errorf("got %v, err %v, calls %d and %d", got, err, skip.calls, next.calls)
	}

	skip.err = errors.New("the details server is slow")
	if _, err := r.TicketDetails(ctx, []string{"ABC-1"}); err == nil || errors.Is(err, integrations.ErrNoDetails) || next.calls != 1 {
		t.Errorf("err = %v, second called %d times", err, next.calls)
	}
}

func feedTicket(key, title, notes string) integrations.Ticket {
	return integrations.Ticket{Key: key, Title: title, Notes: notes}
}

// setUpFeed switches the refreshing feed on and has it list tickets.
func (e env) setUpFeed(t *testing.T, tickets ...integrations.Ticket) {
	t.Helper()
	if _, err := e.runner.SetEnabled(context.Background(), "feed", true); err != nil {
		t.Fatal(err)
	}
	e.feed.tickets = tickets
}

func (e env) refresh(t *testing.T) {
	t.Helper()
	if err := e.runner.RefreshTickets(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// noted makes an open task with notes and the given ref labels.
func (e env) noted(t *testing.T, title, notes string, refs ...string) domain.Task {
	t.Helper()
	ctx := context.Background()
	batch, err := e.svc.NewBatch(ctx, domain.ActorUser)
	if err != nil {
		t.Fatal(err)
	}
	var rs []domain.Ref
	for _, r := range refs {
		rs = append(rs, domain.Ref{Label: r})
	}
	tk, err := e.svc.CreateTask(ctx, batch, service.TaskFields{Title: title, Notes: notes, Refs: rs})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func (e env) get(t *testing.T, id int64) domain.Task {
	t.Helper()
	tk, err := e.svc.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

// recordOf is what the refresh last wrote to a task, or nil when it has no record.
func (e env) recordOf(t *testing.T, id int64) *service.TicketRecord {
	t.Helper()
	var r service.TicketRecord
	err := e.db.QueryRow(`SELECT title, notes FROM ticket_records WHERE task_id = ?`, id).Scan(&r.Title, &r.Notes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return &r
}

func TestRefreshTicketsUpdatesATaskFromATypedKey(t *testing.T) {
	e := newEnv(t)
	e.setUpFeed(t, feedTicket("flex1-666", "Login fails on Safari", "Story · In Progress"))
	task := e.noted(t, "Fix FLEX1-666 login", "", "FLEX1-666")

	e.refresh(t)

	got := e.get(t, task.ID)
	if got.Title != "Login fails on Safari" || got.Notes != "Story · In Progress" {
		t.Errorf("title %q, notes %q", got.Title, got.Notes)
	}
}

func TestRefreshTicketsMatchesPastThePickListsCap(t *testing.T) {
	e := newEnv(t)
	var tickets []integrations.Ticket
	for i := 1; i <= 60; i++ {
		key := fmt.Sprintf("ACME-%d", i)
		tickets = append(tickets, feedTicket(key, "Ticket "+key, ""))
	}
	e.setUpFeed(t, tickets...)
	task := e.task(t, "Old title", false, "ACME-55")

	e.refresh(t)

	if got := e.get(t, task.ID).Title; got != "Ticket ACME-55" {
		t.Errorf("title = %q", got)
	}
}

func TestRefreshTicketsCountsOnlyOpenTasksAndListedKeys(t *testing.T) {
	e := newEnv(t)
	e.setUpFeed(t, feedTicket("ACME-7", "Seven", ""))
	// A task's other refs don't stop it, and a closed task that holds the key isn't another holder.
	task := e.task(t, "Old title", false, "ACME-99", "acme-7")
	e.task(t, "Finished", true, "ACME-7")

	e.refresh(t)

	if got := e.get(t, task.ID).Title; got != "Seven" {
		t.Errorf("title = %q", got)
	}
}

func TestRefreshTicketsTakesTheFirstTicketOfARepeatedKey(t *testing.T) {
	e := newEnv(t)
	e.setUpFeed(t, feedTicket("acme-7", "First", ""), feedTicket(" ACME-7 ", "Second", ""))
	task := e.task(t, "Old title", false, "ACME-7")

	e.refresh(t)

	if got := e.get(t, task.ID).Title; got != "First" {
		t.Errorf("title = %q", got)
	}
}

func TestRefreshTicketsLeavesAloneATaskItCannotNameOneTicketFor(t *testing.T) {
	seven := feedTicket("ACME-7", "Seven", "New notes")
	eight := feedTicket("ACME-8", "Eight", "New notes")
	cases := map[string]struct {
		feed  []integrations.Ticket
		setUp func(t *testing.T, e env) []domain.Task
	}{
		"Two listed keys on one task": {
			feed: []integrations.Ticket{seven, eight},
			setUp: func(t *testing.T, e env) []domain.Task {
				return []domain.Task{e.task(t, "Both", false, "ACME-7", "ACME-8")}
			},
		},
		"One key on two tasks": {
			feed: []integrations.Ticket{seven},
			setUp: func(t *testing.T, e env) []domain.Task {
				return []domain.Task{e.task(t, "First", false, "ACME-7"), e.task(t, "Second", false, "acme-7")}
			},
		},
		"A ticket that left the feed": {
			feed: []integrations.Ticket{eight},
			setUp: func(t *testing.T, e env) []domain.Task {
				return []domain.Task{e.task(t, "Gone", false, "ACME-7")}
			},
		},
		"A task with no ref": {
			feed: []integrations.Ticket{seven},
			setUp: func(t *testing.T, e env) []domain.Task {
				return []domain.Task{e.task(t, "Plain", false)}
			},
		},
		"A done task": {
			feed: []integrations.Ticket{seven},
			setUp: func(t *testing.T, e env) []domain.Task {
				return []domain.Task{e.task(t, "Finished", true, "ACME-7")}
			},
		},
		"A dropped task": {
			feed: []integrations.Ticket{seven},
			setUp: func(t *testing.T, e env) []domain.Task {
				tk := e.task(t, "Dropped", false, "ACME-7")
				batch, err := e.svc.NewBatch(context.Background(), domain.ActorUser)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := e.svc.SetTaskStatus(context.Background(), batch, tk.ID, domain.StatusDropped); err != nil {
					t.Fatal(err)
				}
				return []domain.Task{tk}
			},
		},
		"A deleted task": {
			feed: []integrations.Ticket{seven},
			setUp: func(t *testing.T, e env) []domain.Task {
				tk := e.task(t, "Deleted", false, "ACME-7")
				batch, err := e.svc.NewBatch(context.Background(), domain.ActorUser)
				if err != nil {
					t.Fatal(err)
				}
				if err := e.svc.DeleteTask(context.Background(), batch, tk.ID); err != nil {
					t.Fatal(err)
				}
				return nil
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.setUpFeed(t, c.feed...)
			tasks := c.setUp(t, e)
			before := map[int64]domain.Task{}
			for _, tk := range tasks {
				before[tk.ID] = e.get(t, tk.ID)
			}
			batches := e.lastBatch(t)

			e.refresh(t)

			for id, was := range before {
				if got := e.get(t, id); got.Title != was.Title || got.Notes != was.Notes {
					t.Errorf("task %d: title %q, notes %q; was %q, %q", id, got.Title, got.Notes, was.Title, was.Notes)
				}
				if rec := e.recordOf(t, id); rec != nil {
					t.Errorf("task %d got the record %+v", id, rec)
				}
			}
			if e.lastBatch(t) != batches {
				t.Error("the refresh opened a batch")
			}
		})
	}
}

func TestRefreshTicketsAsksNoFeedThatIsOff(t *testing.T) {
	e := newEnv(t)
	e.feed.tickets = []integrations.Ticket{feedTicket("ACME-7", "Seven", "")}
	task := e.task(t, "Old title", false, "ACME-7")
	batches := e.lastBatch(t)

	e.refresh(t)

	if e.feed.calls != 0 || e.get(t, task.ID).Title != "Old title" || e.lastBatch(t) != batches {
		t.Errorf("calls %d, title %q", e.feed.calls, e.get(t, task.ID).Title)
	}

	e.setUpFeed(t, e.feed.tickets...)
	e.refresh(t)
	if e.feed.calls != 1 || e.get(t, task.ID).Title != "Seven" {
		t.Errorf("once on: calls %d, title %q", e.feed.calls, e.get(t, task.ID).Title)
	}
}

func TestRefreshTicketsChangesNothingWhenTheFeedFails(t *testing.T) {
	e := newEnv(t)
	applied, stop := e.hub.Subscribe("batch.applied")
	defer stop()
	e.setUpFeed(t, feedTicket("ACME-7", "Seven", ""))
	e.feed.err = errors.New("Can't reach the ticket feed — is it running?")
	task := e.task(t, "Old title", false, "ACME-7")
	batches := e.lastBatch(t)

	err := e.runner.RefreshTickets(context.Background())

	if err == nil || err.Error() != "Can't reach the ticket feed — is it running?" {
		t.Errorf("err = %v", err)
	}
	if e.get(t, task.ID).Title != "Old title" || e.lastBatch(t) != batches || len(applied) != 0 {
		t.Errorf("title %q, published %d", e.get(t, task.ID).Title, len(applied))
	}
}

func TestRefreshTicketsPublishesOneUserBatchFromTheTickets(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	applied, stop := e.hub.Subscribe("batch.applied")
	defer stop()
	e.setUpFeed(t, feedTicket("ACME-7", "Seven, renamed", "Story · In Progress"), feedTicket("ACME-8", "Eight, renamed", ""))
	e.noted(t, "Seven", "Story · To Do", "ACME-7")
	e.noted(t, "Eight", "", "ACME-8")

	e.refresh(t)

	if len(applied) != 1 {
		t.Fatalf("published %d messages, want 1", len(applied))
	}
	m := <-applied
	got, ok := m.Data.(stream.BatchApplied)
	if !ok || got.Source != stream.SourceTickets || got.BatchID != e.lastBatch(t) || len(got.Activity) != 2 {
		t.Errorf("published %+v", m.Data)
	}
	var actor string
	if err := e.db.QueryRowContext(ctx, `SELECT actor FROM batches WHERE id = ?`, got.BatchID).Scan(&actor); err != nil || actor != string(domain.ActorUser) {
		t.Errorf("actor %q, err %v", actor, err)
	}

	e.refresh(t)
	if len(applied) != 0 || e.lastBatch(t) != got.BatchID {
		t.Errorf("a refresh with nothing new published %d messages", len(applied))
	}
}

func TestRefreshTicketsAsksEveryFeedThatIsOnAndPublishesOneBatch(t *testing.T) {
	second := &listing{id: "second"}
	e := newEnvWith(t, func(*sql.DB) secrets.Store { return secrets.Keychain{} }, second)
	applied, stop := e.hub.Subscribe("batch.applied")
	defer stop()
	e.setUpFeed(t, feedTicket("ACME-7", "Seven, renamed", ""), feedTicket("ACME-9", "Nine from the first", ""))
	if _, err := e.runner.SetEnabled(context.Background(), "second", true); err != nil {
		t.Fatal(err)
	}
	second.tickets = []integrations.Ticket{feedTicket("ACME-8", "Eight, renamed", ""), feedTicket("ACME-9", "Nine from the second", "")}
	seven := e.noted(t, "Seven", "", "ACME-7")
	eight := e.noted(t, "Eight", "", "ACME-8")
	nine := e.noted(t, "Nine", "", "ACME-9")

	e.refresh(t)

	if e.feed.calls != 1 || second.calls != 1 {
		t.Errorf("asked %d and %d times, want once each", e.feed.calls, second.calls)
	}
	titles := []string{e.get(t, seven.ID).Title, e.get(t, eight.ID).Title, e.get(t, nine.ID).Title}
	if diff := cmp.Diff([]string{"Seven, renamed", "Eight, renamed", "Nine from the first"}, titles); diff != "" {
		t.Errorf("titles (-want +got):\n%s", diff)
	}
	if len(applied) != 1 {
		t.Fatalf("published %d messages, want 1", len(applied))
	}
	got, ok := (<-applied).Data.(stream.BatchApplied)
	if !ok || got.Source != stream.SourceTickets || got.BatchID != e.lastBatch(t) || len(got.Activity) != 3 {
		t.Errorf("published %+v", got)
	}
}

func TestAddRecordsATickedFeedTicketSoTheNextRefreshReplacesItsText(t *testing.T) {
	e := newEnv(t)
	e.setUpFeed(t)
	_, tasks, err := e.runner.Add(context.Background(), "feed", []integrations.Ticket{feedTicket("ACME-7", "Fix the login", "Story · To Do")})
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %+v, err %v", tasks, err)
	}
	want := &service.TicketRecord{Title: "Fix the login", Notes: "Story · To Do"}
	if diff := cmp.Diff(want, e.recordOf(t, tasks[0].ID)); diff != "" {
		t.Errorf("record (-want +got):\n%s", diff)
	}

	e.feed.tickets = []integrations.Ticket{feedTicket("ACME-7", "Fix the login", "Story · In Progress")}
	e.refresh(t)

	if got := e.get(t, tasks[0].ID).Notes; got != "Story · In Progress" {
		t.Errorf("notes = %q", got)
	}
}

func TestAddFromAnotherIntegrationLeavesNoRecordSoTheRefreshAddsTheFeedsText(t *testing.T) {
	e := newEnv(t)
	e.setUpBoard(t)
	e.setUpFeed(t)
	_, tasks, err := e.runner.Add(context.Background(), "board", []integrations.Ticket{feedTicket("ACME-9", "Jira title", "From Jira")})
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %+v, err %v", tasks, err)
	}
	if rec := e.recordOf(t, tasks[0].ID); rec != nil {
		t.Errorf("record = %+v, want none", rec)
	}

	e.feed.tickets = []integrations.Ticket{feedTicket("ACME-9", "Jira title", "Story · To Do")}
	e.refresh(t)

	if got := e.get(t, tasks[0].ID).Notes; got != "From Jira\n\nStory · To Do" {
		t.Errorf("notes = %q", got)
	}
}
