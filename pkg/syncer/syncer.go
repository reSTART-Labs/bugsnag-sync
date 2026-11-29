// Package syncer copia los errores de Bugsnag a la base: una corrida baja los
// grupos y las ocurrencias recientes de cada proyecto, los guarda sin duplicar,
// purga las ocurrencias viejas y deja la corrida anotada en sync_runs.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/reSTART-Labs/bugsnag-sync/pkg/client"
	"github.com/reSTART-Labs/bugsnag-sync/pkg/model"
	"github.com/reSTART-Labs/bugsnag-sync/pkg/store"
)

// API es lo que syncer necesita de Bugsnag (client.Client lo cumple).
type API interface {
	Project(ctx context.Context, projectID string) (client.Object, error)
	ErrorsSeenSince(ctx context.Context, projectID string, since time.Time) ([]client.Object, error)
	EventsSince(ctx context.Context, projectID string, since time.Time) ([]client.Object, error)
}

type Options struct {
	ProjectIDs []string
	// EventsSince: ventana de ocurrencias por corrida. Más larga que el intervalo
	// del cron para que una corrida fallida no deje huecos (las repetidas se ignoran).
	EventsSince time.Duration
	// GroupsSince: grupos vistos en esta ventana se refrescan (estado, totales),
	// aunque no hayan tenido ocurrencias en EventsSince.
	GroupsSince   time.Duration
	RetentionDays int // 0 = no purgar
	KeepIP        bool
	Now           func() time.Time
	Log           *slog.Logger
}

// Run hace una corrida completa. Si falla un proyecto sigue con los demás, y la
// corrida queda como fallida con el detalle en sync_runs.error.
func Run(ctx context.Context, api API, st store.Store, o Options) (store.RunResult, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	runID, err := st.StartRun(ctx)
	if err != nil {
		return store.RunResult{}, fmt.Errorf("registrar la corrida: %w", err)
	}
	now := o.Now()
	var res store.RunResult
	var errs []error
	for _, pid := range o.ProjectIDs {
		if err := syncProject(ctx, api, st, o, pid, now, &res); err != nil {
			o.Log.Error("proyecto con error", "project", pid, "err", err)
			errs = append(errs, fmt.Errorf("proyecto %s: %w", pid, err))
			continue
		}
		res.Projects++
	}
	if o.RetentionDays > 0 {
		n, err := st.PruneEvents(ctx, now.AddDate(0, 0, -o.RetentionDays))
		if err != nil {
			errs = append(errs, fmt.Errorf("purga: %w", err))
		}
		res.EventsPruned = n
	}
	res.Err = errors.Join(errs...)
	// Anotar el fin aunque el contexto se haya cancelado (p. ej. timeout del cron).
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := st.FinishRun(finishCtx, runID, res); err != nil {
		return res, errors.Join(res.Err, fmt.Errorf("cerrar la corrida: %w", err))
	}
	return res, res.Err
}

func syncProject(ctx context.Context, api API, st store.Store, o Options, pid string, now time.Time, res *store.RunResult) error {
	po, err := api.Project(ctx, pid)
	if err != nil {
		return err
	}
	p := model.ProjectFrom(po)
	if p.ID == "" {
		p.ID = pid
	}
	if err := st.UpsertProject(ctx, p); err != nil {
		return fmt.Errorf("guardar proyecto: %w", err)
	}

	raws, err := api.ErrorsSeenSince(ctx, pid, now.Add(-o.GroupsSince))
	if err != nil {
		return err
	}
	groups := make([]model.Group, 0, len(raws))
	for _, r := range raws {
		g, err := model.GroupFrom(r, p.ID, p.HTMLURL)
		if err != nil {
			return err
		}
		groups = append(groups, g)
	}
	if err := st.UpsertGroups(ctx, groups); err != nil {
		return fmt.Errorf("guardar grupos: %w", err)
	}
	res.Groups += len(groups)

	evRaws, err := api.EventsSince(ctx, pid, now.Add(-o.EventsSince))
	if err != nil {
		return err
	}
	events := make([]model.Event, 0, len(evRaws))
	for _, r := range evRaws {
		e, err := model.EventFrom(r, p.ID, o.KeepIP)
		if err != nil {
			return err
		}
		if e.ID == "" || e.ReceivedAt.IsZero() {
			continue
		}
		events = append(events, e)
	}
	n, err := st.InsertEvents(ctx, events)
	if err != nil {
		return fmt.Errorf("guardar ocurrencias: %w", err)
	}
	res.EventsSeen += len(events)
	res.EventsInserted += n
	o.Log.Info("proyecto sincronizado", "project", pid, "name", p.Name, "groups", len(groups), "events", len(events), "new", n)
	return nil
}

// ParseWindow acepta "90m", "2h", "30d" (días, que time.ParseDuration no conoce).
func ParseWindow(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("ventana inválida %q (ejemplos: 2h, 30d)", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("ventana inválida %q (ejemplos: 2h, 30d)", s)
	}
	return d, nil
}

// ParseProjectIDs separa por comas o espacios y quita repetidos.
func ParseProjectIDs(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}
