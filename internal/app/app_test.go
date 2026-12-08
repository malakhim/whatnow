package app_test

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/jameynakama/whatnow/internal/app"
	"github.com/jameynakama/whatnow/internal/domain"
	"github.com/jameynakama/whatnow/internal/integrations"
	"github.com/jameynakama/whatnow/internal/llm"
	"github.com/jameynakama/whatnow/internal/llm/fake"
	"github.com/jameynakama/whatnow/internal/service"
	"github.com/jameynakama/whatnow/internal/settings"
	"github.com/jameynakama/whatnow/internal/store"
)

func fakeClient(context.Context, settings.Clients, settings.Settings) (llm.Client, settings.ProviderConfig, error) {
	return fake.Client{}, settings.ProviderConfig{}, nil
}

func open(t *testing.T, path string) *app.App {
	t.Helper()
	a, err := app.Open(app.Options{DBPath: path, NewClient: fakeClient, Now: time.Now, Loc: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func TestOpenPutsTheDatabaseInTheUserConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	a := open(t, "")
	want := filepath.Join(dir, "whatnow", "whatnow.db")
	if a.DBPath != want {
		t.Errorf("DBPath = %q, want %q", a.DBPath, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Error(err)
	}
}

func TestOpenCleansUpCapturesInTheBackground(t *testing.T) {
	a := open(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := context.Background()
	applied, stop := a.Hub.Subscribe("batch.applied")
	defer stop()

	batch, err := a.Service.NewBatch(ctx, domain.ActorUser)
	if err != nil {
		t.Fatal(err)
	}
	task, err := a.Service.CreateTask(ctx, batch, service.TaskFields{RawText: "buy milk and call mom"})
	if err != nil {
		t.Fatal(err)
	}
	a.Cleanup.Enqueue(task)

	select {
	case <-applied:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup never applied a batch")
	}
	tasks, err := a.Service.ListTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks after cleanup, want 2", len(tasks))
	}
}

func TestCloseClosesTheDatabase(t *testing.T) {
	a, err := app.Open(app.Options{DBPath: filepath.Join(t.TempDir(), "test.db"), NewClient: fakeClient, Now: time.Now, Loc: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.DB.Ping(); err == nil {
		t.Error("the database still answers after Close")
	}
}

func TestOpenFailsWithNoUserConfigDir(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if _, err := app.Open(app.Options{NewClient: fakeClient, Now: time.Now, Loc: time.UTC}); err == nil {
		t.Error("Open succeeded with no home")
	}
}

func TestOpenFailsWhenTheDatabaseCantOpen(t *testing.T) {
	if _, err := app.Open(app.Options{DBPath: t.TempDir(), NewClient: fakeClient, Now: time.Now, Loc: time.UTC}); err == nil {
		t.Error("Open succeeded on a directory")
	}
}

func TestOpenFailsWhenTheDatabaseDirCantBeMade(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Open(app.Options{DBPath: filepath.Join(file, "whatnow.db"), NewClient: fakeClient, Now: time.Now, Loc: time.UTC}); err == nil {
		t.Error("Open succeeded under a file")
	}
}

func TestACaptureReportsAFailureWhenSettingsCantBeRead(t *testing.T) {
	a := open(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := context.Background()
	if _, err := a.DB.ExecContext(ctx, `INSERT INTO settings (id, body) VALUES (1, '{')`); err != nil {
		t.Fatal(err)
	}
	failed, stop := a.Hub.Subscribe("cleanup.failed")
	defer stop()

	batch, err := a.Service.NewBatch(ctx, domain.ActorUser)
	if err != nil {
		t.Fatal(err)
	}
	task, err := a.Service.CreateTask(ctx, batch, service.TaskFields{RawText: "buy milk"})
	if err != nil {
		t.Fatal(err)
	}
	a.Cleanup.Enqueue(task)

	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup never reported the failure")
	}
}

func openHosted(t *testing.T, path string, zone string) *app.App {
	t.Helper()
	if zone != "" {
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		s := settings.Defaults()
		s.TimeZone = zone
		if err := settings.Save(context.Background(), db, s); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
	a, err := app.Open(app.Options{DBPath: path, NewClient: fakeClient, Now: time.Now, Loc: time.UTC, Hosted: &app.Hosted{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func TestOpenHostedUsesUserTimeZone(t *testing.T) {
	a := openHosted(t, filepath.Join(t.TempDir(), "u.db"), "America/Chicago")
	if got := a.Loc.String(); got != "America/Chicago" {
		t.Errorf("Loc = %q, want America/Chicago", got)
	}
}

func TestOpenHostedFallsBackToUTC(t *testing.T) {
	a := openHosted(t, filepath.Join(t.TempDir(), "u.db"), "")
	if got := a.Loc.String(); got != "UTC" {
		t.Errorf("Loc = %q, want UTC", got)
	}
}

func hasView(t *testing.T, a *app.App, id string) bool {
	t.Helper()
	views, err := a.Integrations.Views(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(views, func(v integrations.View) bool { return v.ID == id })
}

func TestOpenHostedLeavesOutReviewQueue(t *testing.T) {
	keyring.MockInit()
	hosted := openHosted(t, filepath.Join(t.TempDir(), "h.db"), "")
	local := open(t, filepath.Join(t.TempDir(), "l.db"))
	if hasView(t, hosted, "reviewqueue") {
		t.Error("hosted app offers reviewqueue")
	}
	if !hasView(t, local, "reviewqueue") {
		t.Error("local app lost reviewqueue")
	}
}

func TestOpenOffersTheTicketFeedLocalAndHosted(t *testing.T) {
	keyring.MockInit()
	apps := map[string]*app.App{
		"local":  open(t, filepath.Join(t.TempDir(), "l.db")),
		"hosted": openHosted(t, filepath.Join(t.TempDir(), "h.db"), ""),
	}
	for mode, a := range apps {
		v, err := a.Integrations.View(context.Background(), "ticketfeed")
		if err != nil {
			t.Errorf("%s app: %v", mode, err)
		} else if v.Pushable {
			t.Errorf("%s app's ticketfeed is pushable", mode)
		}
	}
}

func TestOpenGivesThePlannerTheTicketFeedsDetails(t *testing.T) {
	keyring.MockInit()
	requests := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- r.Method + " " + r.URL.Path + " " + string(body)
		io.WriteString(w, `{"details": [{"key": "acme-7", "text": "Story, In Progress"}]}`)
	}))
	defer srv.Close()
	a := open(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := context.Background()

	if _, err := a.Integrations.Save(ctx, "ticketfeed", integrations.Update{Values: map[string]string{
		"url":         srv.URL + "/tickets",
		"details_url": srv.URL + "/ticket-details",
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Integrations.SetEnabled(ctx, "ticketfeed", true); err != nil {
		t.Fatal(err)
	}

	got, err := a.Planner.TicketDetails(ctx, []string{"ACME-7"})
	if err != nil {
		t.Fatal(err)
	}
	if got["ACME-7"] != "Story, In Progress" {
		t.Errorf("details = %v, want the text for ACME-7", got)
	}
	if len(requests) != 1 {
		t.Fatalf("the details address got %d requests, want 1", len(requests))
	}
	want := `POST /ticket-details {"keys":["ACME-7"]}`
	if req := <-requests; req != want {
		t.Errorf("request = %q, want %q", req, want)
	}
}

// startDayWithFeed adds a task for ACME-7, points the app's Ticket feed at the address, and starts
// the day.
func startDayWithFeed(t *testing.T, a *app.App, addr string) domain.Task {
	t.Helper()
	ctx := context.Background()
	batch, err := a.Service.NewBatch(ctx, domain.ActorUser)
	if err != nil {
		t.Fatal(err)
	}
	task, err := a.Service.CreateTask(ctx, batch, service.TaskFields{
		Title: "Fix ACME-7 login", Refs: []domain.Ref{{Label: "ACME-7"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Integrations.Save(ctx, "ticketfeed", integrations.Update{Values: map[string]string{"url": addr}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Integrations.SetEnabled(ctx, "ticketfeed", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Planner.StartDay(ctx, 3, "", nil); err != nil {
		t.Fatal(err)
	}
	got, err := a.Service.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOpenRefreshesTicketTasksWhenTheDayStarts(t *testing.T) {
	keyring.MockInit()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"tickets": [{"key": "acme-7", "title": "Login fails on Safari", "notes": "Story · In Progress"}]}`)
	}))
	defer srv.Close()

	got := startDayWithFeed(t, open(t, filepath.Join(t.TempDir(), "test.db")), srv.URL+"/tickets")

	if got.Title != "Login fails on Safari" || got.Notes != "Story · In Progress" {
		t.Errorf("task = %q, %q; want the feed's title and notes", got.Title, got.Notes)
	}
}

// A hosted app can't reach the test feed's private address, so its refresh fails. Its log shows
// that the refresh ran, and the day starts anyway.
func TestOpenHostedRefreshesWhenTheDayStarts(t *testing.T) {
	keyring.MockInit()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"tickets": [{"key": "acme-7", "title": "Login fails on Safari", "notes": ""}]}`)
	}))
	defer srv.Close()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	got := startDayWithFeed(t, openHosted(t, filepath.Join(t.TempDir(), "h.db"), ""), srv.URL+"/tickets")

	if !strings.Contains(logged.String(), "ticket refresh: ") {
		t.Errorf("log = %q, want the hosted app's refresh to have run", logged.String())
	}
	if got.Title != "Fix ACME-7 login" {
		t.Errorf("title = %q, want it unchanged after a failed refresh", got.Title)
	}
}

func TestOpenHostedSealsKeys(t *testing.T) {
	a := openHosted(t, filepath.Join(t.TempDir(), "u.db"), "")
	ctx := context.Background()
	if err := a.Clients.Keys.Set(ctx, settings.Anthropic, "k"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM secrets`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("secrets rows = %d, want 1", n)
	}
}
