// Package store guarda en la base lo que baja sync. Store es la interfaz que usa
// sync; hoy la implementa Postgres (NewPostgres). Para MySQL bastaría otra
// implementación con sus propias migraciones.
package store

import (
	"context"
	"time"

	"github.com/reSTART-Labs/bugsnag-sync/pkg/model"
)

type RunResult struct {
	Projects       int
	Groups         int
	EventsSeen     int
	EventsInserted int
	EventsPruned   int
	Err            error
}

type Store interface {
	Migrate(ctx context.Context) error
	StartRun(ctx context.Context) (int64, error)
	FinishRun(ctx context.Context, id int64, r RunResult) error
	UpsertProject(ctx context.Context, p model.Project) error
	UpsertGroups(ctx context.Context, gs []model.Group) error
	// InsertEvents agrega las ocurrencias nuevas y devuelve cuántas lo eran.
	InsertEvents(ctx context.Context, es []model.Event) (int, error)
	// PruneEvents borra las ocurrencias recibidas antes de `before`.
	PruneEvents(ctx context.Context, before time.Time) (int, error)
	Close()
}
