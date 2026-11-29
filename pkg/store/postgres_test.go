package store

// Prueba contra un Postgres real. Corre solo si TEST_DATABASE_URL está definida
// (CI levanta uno en Docker; en local: ver README, "Tests").
//
// Cada test usa una base nueva y la borra al final, así no toca datos de nadie.

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/reSTART-Labs/bugsnag-sync/pkg/model"
)

func freshDB(t *testing.T) (*Postgres, string) {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("sin TEST_DATABASE_URL")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("bugsnag_sync_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(base)
	u.Path = "/" + name
	st, err := NewPostgres(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		st.Close()
		admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)") //nolint:errcheck
		admin.Close(ctx)
	})
	return st, u.String()
}

func TestPostgresEndToEnd(t *testing.T) {
	st, _ := freshDB(t)
	ctx := context.Background()

	// Migrar dos veces no falla ni duplica.
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("segunda migración: %v", err)
	}

	id, err := st.StartRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertProject(ctx, model.Project{ID: "p1", Name: "API", HTMLURL: "https://app.bugsnag.com/o/api"}); err != nil {
		t.Fatal(err)
	}
	seen := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	g := model.Group{ID: "g1", ProjectID: "p1", ErrorClass: "TypeError", Status: "open",
		ReleaseStages: []string{"production"}, LastSeen: &seen, EventsTotal: 3, Raw: []byte(`{"id":"g1"}`)}
	if err := st.UpsertGroups(ctx, []model.Group{g}); err != nil {
		t.Fatal(err)
	}
	// Se resolvió en Bugsnag: la siguiente corrida lo actualiza.
	g.Status, g.EventsTotal = "fixed", 5
	if err := st.UpsertGroups(ctx, []model.Group{g}); err != nil {
		t.Fatal(err)
	}

	old := time.Now().AddDate(0, 0, -200)
	events := []model.Event{
		{ID: "e1", ErrorID: "g1", ProjectID: "p1", ReceivedAt: seen, UserID: "u1", Raw: []byte(`{"id":"e1"}`)},
		{ID: "e2", ErrorID: "g1", ProjectID: "p1", ReceivedAt: old, Raw: []byte(`{"id":"e2"}`)},
	}
	n, err := st.InsertEvents(ctx, events)
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	n, err = st.InsertEvents(ctx, events)
	if err != nil || n != 0 {
		t.Fatalf("repetidas: n=%d err=%v", n, err)
	}
	pruned, err := st.PruneEvents(ctx, time.Now().AddDate(0, 0, -180))
	if err != nil || pruned != 1 {
		t.Fatalf("pruned=%d err=%v", pruned, err)
	}
	if err := st.FinishRun(ctx, id, RunResult{Projects: 1, Groups: 1, EventsSeen: 2, EventsInserted: 2, EventsPruned: 1}); err != nil {
		t.Fatal(err)
	}

	var status string
	var total int64
	if err := st.pool.QueryRow(ctx, `SELECT status, events_total FROM bugsnag.error_groups WHERE id = 'g1'`).Scan(&status, &total); err != nil {
		t.Fatal(err)
	}
	if status != "fixed" || total != 5 {
		t.Fatalf("grupo: %s %d", status, total)
	}
	var count int
	st.pool.QueryRow(ctx, `SELECT count(*) FROM bugsnag.error_events`).Scan(&count) //nolint:errcheck
	if count != 1 {
		t.Fatalf("ocurrencias: %d", count)
	}
	var ok bool
	var user *string
	st.pool.QueryRow(ctx, `SELECT ok FROM bugsnag.sync_runs WHERE id = $1`, id).Scan(&ok)         //nolint:errcheck
	st.pool.QueryRow(ctx, `SELECT user_id FROM bugsnag.error_events WHERE id = 'e1'`).Scan(&user) //nolint:errcheck
	if !ok || user == nil || *user != "u1" {
		t.Fatalf("ok=%v user=%v", ok, user)
	}
}

func TestFinishRunAnotaElError(t *testing.T) {
	st, _ := freshDB(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	id, _ := st.StartRun(ctx)
	if err := st.FinishRun(ctx, id, RunResult{Err: fmt.Errorf("proyecto p1: HTTP 401")}); err != nil {
		t.Fatal(err)
	}
	var ok bool
	var msg string
	st.pool.QueryRow(ctx, `SELECT ok, error FROM bugsnag.sync_runs WHERE id = $1`, id).Scan(&ok, &msg) //nolint:errcheck
	if ok || !strings.Contains(msg, "401") {
		t.Fatalf("ok=%v msg=%q", ok, msg)
	}
}

// Con un rol que solo es dueño del esquema bugsnag (como records_errors en BoGy),
// migrate funciona sin permiso de CREATE en la base.
func TestMigrateConRolDuenoDelEsquema(t *testing.T) {
	st, dbURL := freshDB(t)
	ctx := context.Background()
	role := fmt.Sprintf("errors_%d", time.Now().UnixNano())
	for _, q := range []string{
		"CREATE ROLE " + role + " LOGIN PASSWORD 'x'",
		"REVOKE CREATE ON SCHEMA public FROM PUBLIC",
		"CREATE SCHEMA bugsnag AUTHORIZATION " + role,
	} {
		if _, err := st.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		admin, err := pgx.Connect(ctx, os.Getenv("TEST_DATABASE_URL"))
		if err == nil {
			admin.Exec(ctx, "DROP ROLE IF EXISTS "+role) //nolint:errcheck
			admin.Close(ctx)
		}
	})
	u, _ := url.Parse(dbURL)
	u.User = url.UserPassword(role, "x")
	limited, err := NewPostgres(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := limited.Migrate(ctx); err != nil {
		t.Fatalf("migrate con rol acotado: %v", err)
	}
	// Antes de borrar la base, soltar lo que es del rol para poder dropearlo.
	limited.Close()
	st.pool.Exec(ctx, "DROP SCHEMA bugsnag CASCADE") //nolint:errcheck
}
