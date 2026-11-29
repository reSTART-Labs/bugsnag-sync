package store

import (
	"context"
	"embed"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/reSTART-Labs/bugsnag-sync/pkg/model"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Llave del advisory lock: dos migrate a la vez (dos réplicas) no chocan.
const migrateLock = 7461232901

type Postgres struct{ pool *pgxpool.Pool }

func NewPostgres(ctx context.Context, url string) (*Postgres, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL inválida: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("no se pudo conectar a la base: %w", err)
	}
	return &Postgres{pool: pool}, nil
}

func (s *Postgres) Close() { s.pool.Close() }

// Migrate aplica en orden las migraciones de migrations/ que falten. Cada una va
// en su transacción y queda anotada en bugsnag.schema_migrations.
func (s *Postgres) Migrate(ctx context.Context) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrateLock); err != nil {
		return err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, migrateLock) //nolint:errcheck

	// El esquema puede venir creado de antes (en BoGy lo crea roles.sql, con dueño
	// records_errors): IF NOT EXISTS no exige permiso de CREATE en la base.
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'bugsnag')`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := conn.Exec(ctx, `CREATE SCHEMA bugsnag`); err != nil {
			return fmt.Errorf("crear el esquema bugsnag: %w", err)
		}
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS bugsnag.schema_migrations (
		version integer PRIMARY KEY, name text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}

	applied := map[int]bool{}
	rows, err := conn.Query(ctx, `SELECT version FROM bugsnag.schema_migrations`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return err
		}
		applied[v] = true
	}
	rows.Close()

	files, err := migrationFiles()
	if err != nil {
		return err
	}
	for _, f := range files {
		if applied[f.version] {
			continue
		}
		sql, err := migrationsFS.ReadFile("migrations/" + f.name)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO bugsnag.schema_migrations (version, name) VALUES ($1, $2)`, f.version, f.name)
			return err
		})
		if err != nil {
			return fmt.Errorf("migración %s: %w", f.name, err)
		}
	}
	return nil
}

type migrationFile struct {
	version int
	name    string
}

func migrationFiles() ([]migrationFile, error) {
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var out []migrationFile
	for _, e := range entries {
		num, _, ok := strings.Cut(e.Name(), "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil {
			return nil, fmt.Errorf("migración con nombre inválido: %s (se espera 001_nombre.sql)", e.Name())
		}
		out = append(out, migrationFile{version: v, name: e.Name()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

func (s *Postgres) StartRun(ctx context.Context) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO bugsnag.sync_runs DEFAULT VALUES RETURNING id`).Scan(&id)
	return id, err
}

func (s *Postgres) FinishRun(ctx context.Context, id int64, r RunResult) error {
	var errText *string
	if r.Err != nil {
		t := r.Err.Error()
		errText = &t
	}
	_, err := s.pool.Exec(ctx, `UPDATE bugsnag.sync_runs SET finished_at = now(), ok = $2, projects = $3,
		groups = $4, events_seen = $5, events_inserted = $6, events_pruned = $7, error = $8 WHERE id = $1`,
		id, r.Err == nil, r.Projects, r.Groups, r.EventsSeen, r.EventsInserted, r.EventsPruned, errText)
	return err
}

func (s *Postgres) UpsertProject(ctx context.Context, p model.Project) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO bugsnag.projects (id, name, slug, html_url, synced_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, slug = EXCLUDED.slug,
			html_url = EXCLUDED.html_url, synced_at = now()`, p.ID, p.Name, p.Slug, p.HTMLURL)
	return err
}

func (s *Postgres) UpsertGroups(ctx context.Context, gs []model.Group) error {
	if len(gs) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, g := range gs {
		b.Queue(`INSERT INTO bugsnag.error_groups (id, project_id, error_class, message, context, severity,
			status, release_stages, first_seen, last_seen, events_total, users_total, html_url, raw, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14, now())
			ON CONFLICT (id) DO UPDATE SET project_id = EXCLUDED.project_id, error_class = EXCLUDED.error_class,
				message = EXCLUDED.message, context = EXCLUDED.context, severity = EXCLUDED.severity,
				status = EXCLUDED.status, release_stages = EXCLUDED.release_stages,
				first_seen = EXCLUDED.first_seen, last_seen = EXCLUDED.last_seen,
				events_total = EXCLUDED.events_total, users_total = EXCLUDED.users_total,
				html_url = EXCLUDED.html_url, raw = EXCLUDED.raw, updated_at = now()`,
			g.ID, g.ProjectID, g.ErrorClass, g.Message, g.Context, g.Severity, g.Status, g.ReleaseStages,
			g.FirstSeen, g.LastSeen, g.EventsTotal, g.UsersTotal, g.HTMLURL, g.Raw)
	}
	return s.pool.SendBatch(ctx, b).Close()
}

func (s *Postgres) InsertEvents(ctx context.Context, es []model.Event) (int, error) {
	if len(es) == 0 {
		return 0, nil
	}
	b := &pgx.Batch{}
	for _, e := range es {
		var user *string
		if e.UserID != "" {
			u := e.UserID
			user = &u
		}
		b.Queue(`INSERT INTO bugsnag.error_events (id, error_id, project_id, received_at, release_stage,
			app_version, url, context, severity, unhandled, error_class, message, browser, os, user_id, raw)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
			ON CONFLICT (id) DO NOTHING`,
			e.ID, e.ErrorID, e.ProjectID, e.ReceivedAt, e.ReleaseStage, e.AppVersion, e.URL, e.Context,
			e.Severity, e.Unhandled, e.ErrorClass, e.Message, e.Browser, e.OS, user, e.Raw)
	}
	br := s.pool.SendBatch(ctx, b)
	defer br.Close()
	inserted := 0
	for range es {
		tag, err := br.Exec()
		if err != nil {
			return inserted, err
		}
		inserted += int(tag.RowsAffected())
	}
	return inserted, br.Close()
}

func (s *Postgres) PruneEvents(ctx context.Context, before time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM bugsnag.error_events WHERE received_at < $1`, before)
	return int(tag.RowsAffected()), err
}
