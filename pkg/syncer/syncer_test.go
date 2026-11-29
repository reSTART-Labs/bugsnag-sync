package syncer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/reSTART-Labs/bugsnag-sync/pkg/client"
	"github.com/reSTART-Labs/bugsnag-sync/pkg/model"
	"github.com/reSTART-Labs/bugsnag-sync/pkg/store"
)

type fakeAPI struct {
	failProject string
	since       map[string]time.Time
}

func (f *fakeAPI) Project(_ context.Context, id string) (client.Object, error) {
	if id == f.failProject {
		return nil, errors.New("HTTP 404")
	}
	return client.Object{"id": id, "name": "Proyecto " + id, "html_url": "https://app.bugsnag.com/org/" + id}, nil
}
func (f *fakeAPI) ErrorsSeenSince(_ context.Context, id string, since time.Time) ([]client.Object, error) {
	f.since["groups"] = since
	return []client.Object{{"id": "g-" + id, "error_class": "TypeError", "events": float64(3)}}, nil
}
func (f *fakeAPI) EventsSince(_ context.Context, id string, since time.Time) ([]client.Object, error) {
	f.since["events"] = since
	return []client.Object{
		{"id": "e1-" + id, "error_id": "g-" + id, "received_at": "2026-11-28T11:00:00Z", "request": map[string]any{"clientIp": "1.2.3.4"}},
		{"id": "e2-" + id, "error_id": "g-" + id, "received_at": "2026-11-28T11:30:00Z"},
		{"id": "", "received_at": "2026-11-28T11:30:00Z"}, // sin id: se ignora
	}, nil
}

type fakeStore struct {
	projects []model.Project
	groups   []model.Group
	events   map[string]model.Event
	finished *store.RunResult
	prunedAt time.Time
}

func (s *fakeStore) Migrate(context.Context) error           { return nil }
func (s *fakeStore) StartRun(context.Context) (int64, error) { return 1, nil }
func (s *fakeStore) Close()                                  {}
func (s *fakeStore) UpsertProject(_ context.Context, p model.Project) error {
	s.projects = append(s.projects, p)
	return nil
}
func (s *fakeStore) UpsertGroups(_ context.Context, gs []model.Group) error {
	s.groups = append(s.groups, gs...)
	return nil
}
func (s *fakeStore) InsertEvents(_ context.Context, es []model.Event) (int, error) {
	n := 0
	for _, e := range es {
		if _, ok := s.events[e.ID]; !ok {
			s.events[e.ID] = e
			n++
		}
	}
	return n, nil
}
func (s *fakeStore) PruneEvents(_ context.Context, before time.Time) (int, error) {
	s.prunedAt = before
	return 4, nil
}
func (s *fakeStore) FinishRun(_ context.Context, _ int64, r store.RunResult) error {
	s.finished = &r
	return nil
}

var now = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func opts(ids ...string) Options {
	return Options{
		ProjectIDs: ids, EventsSince: 2 * time.Hour, GroupsSince: 30 * 24 * time.Hour,
		RetentionDays: 180, Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestRunGuardaSinDuplicarYPurga(t *testing.T) {
	api := &fakeAPI{since: map[string]time.Time{}}
	st := &fakeStore{events: map[string]model.Event{}}
	res, err := Run(context.Background(), api, st, opts("p1"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Projects != 1 || res.Groups != 1 || res.EventsSeen != 2 || res.EventsInserted != 2 || res.EventsPruned != 4 {
		t.Fatalf("%+v", res)
	}
	if !api.since["events"].Equal(now.Add(-2*time.Hour)) || !api.since["groups"].Equal(now.Add(-30*24*time.Hour)) {
		t.Fatalf("ventanas: %v", api.since)
	}
	if !st.prunedAt.Equal(now.AddDate(0, 0, -180)) {
		t.Fatalf("purga: %v", st.prunedAt)
	}
	if st.groups[0].HTMLURL != "https://app.bugsnag.com/org/p1/errors/g-p1" {
		t.Fatal(st.groups[0].HTMLURL)
	}
	if strings.Contains(string(st.events["e1-p1"].Raw), "1.2.3.4") {
		t.Fatal("guardó la IP")
	}
	if st.finished == nil || st.finished.Err != nil {
		t.Fatalf("corrida: %+v", st.finished)
	}

	// Segunda corrida con las mismas ocurrencias: no agrega nada.
	res, _ = Run(context.Background(), api, st, opts("p1"))
	if res.EventsInserted != 0 || res.EventsSeen != 2 {
		t.Fatalf("%+v", res)
	}
}

func TestRunSigueSiFallaUnProyectoYAnotaElError(t *testing.T) {
	api := &fakeAPI{failProject: "malo", since: map[string]time.Time{}}
	st := &fakeStore{events: map[string]model.Event{}}
	res, err := Run(context.Background(), api, st, opts("malo", "p2"))
	if err == nil || !strings.Contains(err.Error(), "proyecto malo") {
		t.Fatalf("err = %v", err)
	}
	if res.Projects != 1 || res.EventsInserted != 2 {
		t.Fatalf("debió sincronizar p2: %+v", res)
	}
	if st.finished == nil || st.finished.Err == nil {
		t.Fatal("la corrida debía quedar fallida")
	}
}

func TestSinRetencionNoPurga(t *testing.T) {
	st := &fakeStore{events: map[string]model.Event{}}
	o := opts("p1")
	o.RetentionDays = 0
	if _, err := Run(context.Background(), &fakeAPI{since: map[string]time.Time{}}, st, o); err != nil {
		t.Fatal(err)
	}
	if !st.prunedAt.IsZero() {
		t.Fatal("no debía purgar")
	}
}

func TestParseWindow(t *testing.T) {
	for in, want := range map[string]time.Duration{"2h": 2 * time.Hour, "90m": 90 * time.Minute, "30d": 720 * time.Hour} {
		if got, err := ParseWindow(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "x", "0d", "-2h", "d"} {
		if _, err := ParseWindow(bad); err == nil {
			t.Errorf("%q debió fallar", bad)
		}
	}
}

func TestParseProjectIDs(t *testing.T) {
	got := ParseProjectIDs(" a, b ,a\nc ")
	if strings.Join(got, "|") != "a|b|c" {
		t.Fatal(got)
	}
}
