// bugsnag-sync copia los errores de Bugsnag a una base Postgres propia, para
// verlos desde otra app (p. ej. un backoffice) sin entrar a Bugsnag.
//
//	bugsnag-sync migrate   crea o actualiza las tablas del esquema `bugsnag`
//	bugsnag-sync sync      baja lo reciente y lo guarda (pensado para un cron)
//	bugsnag-sync prune     borra las ocurrencias más antiguas que RETENTION_DAYS
//	bugsnag-sync projects  lista los proyectos que ve el token, con sus IDs
//	bugsnag-sync export    el exporter original, a archivos JSON/CSV
//
// Todo se configura con variables de entorno (o un .env); ver README.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/reSTART-Labs/bugsnag-sync/pkg/client"
	"github.com/reSTART-Labs/bugsnag-sync/pkg/common"
	"github.com/reSTART-Labs/bugsnag-sync/pkg/store"
	"github.com/reSTART-Labs/bugsnag-sync/pkg/syncer"
)

const usage = `Uso: bugsnag-sync <comando>

  migrate    crea o actualiza las tablas del esquema bugsnag (DATABASE_URL)
  sync       baja errores y ocurrencias recientes y los guarda (corre migrate antes)
  prune      borra las ocurrencias más antiguas que RETENTION_DAYS
  projects   lista los proyectos que ve BUGSNAG_TOKEN, con sus IDs
  export     el exporter original a archivos (bugsnag-sync export -h)
  version    muestra la versión

Variables: BUGSNAG_TOKEN, BUGSNAG_PROJECT_IDS, DATABASE_URL, SYNC_SINCE (2h),
SYNC_GROUPS_SINCE (30d), RETENTION_DAYS (180), KEEP_IP (false), SYNC_TIMEOUT (10m).
`

func main() {
	// Las variables ya definidas en el entorno tienen prioridad sobre el .env.
	common.LoadDotEnv(".env")

	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	// Compatibilidad: el exporter original se llamaba solo con flags.
	if len(cmd) > 0 && cmd[0] == '-' && cmd != "-h" && cmd != "--help" && cmd != "-v" && cmd != "--version" {
		cmd, args = "export", os.Args[1:]
	}

	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch cmd {
	case "export":
		runExport(args)
		return
	case "migrate":
		err = withStore(ctx, func(st store.Store) error { return st.Migrate(ctx) })
		if err == nil {
			log.Info("migraciones al día")
		}
	case "sync":
		err = runSync(ctx, log)
	case "prune":
		err = runPrune(ctx, log)
	case "projects":
		err = runProjects(ctx)
	case "version", "-v", "--version":
		fmt.Println(common.PackageVersion)
		return
	case "help", "-h", "--help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "Comando desconocido: %s\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Error("falló", "cmd", cmd, "err", err)
		os.Exit(1)
	}
}

func runSync(ctx context.Context, log *slog.Logger) error {
	token, err := mustEnv("BUGSNAG_TOKEN")
	if err != nil {
		return err
	}
	// Obligatoria: un token personal ve todas las organizaciones del usuario, y no
	// queremos copiar errores de otra empresa por omisión.
	ids := syncer.ParseProjectIDs(os.Getenv("BUGSNAG_PROJECT_IDS"))
	if len(ids) == 0 {
		return fmt.Errorf("falta BUGSNAG_PROJECT_IDS (IDs separados por coma; ver `bugsnag-sync projects`)")
	}
	since, err := syncer.ParseWindow(envOr("SYNC_SINCE", "2h"))
	if err != nil {
		return fmt.Errorf("SYNC_SINCE: %w", err)
	}
	groupsSince, err := syncer.ParseWindow(envOr("SYNC_GROUPS_SINCE", "30d"))
	if err != nil {
		return fmt.Errorf("SYNC_GROUPS_SINCE: %w", err)
	}
	if groupsSince < since {
		groupsSince = since
	}
	retention, err := retentionDays()
	if err != nil {
		return err
	}
	timeout, err := syncer.ParseWindow(envOr("SYNC_TIMEOUT", "10m"))
	if err != nil {
		return fmt.Errorf("SYNC_TIMEOUT: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	return withStore(ctx, func(st store.Store) error {
		// Migrar en cada corrida: es idempotente y así un deploy nuevo no exige un paso aparte.
		if err := st.Migrate(ctx); err != nil {
			return err
		}
		start := time.Now()
		res, err := syncer.Run(ctx, client.New(token), st, syncer.Options{
			ProjectIDs:    ids,
			EventsSince:   since,
			GroupsSince:   groupsSince,
			RetentionDays: retention,
			KeepIP:        envBool("KEEP_IP"),
			Log:           log,
		})
		log.Info("sync terminado", "ok", err == nil, "projects", res.Projects, "groups", res.Groups,
			"events", res.EventsSeen, "new", res.EventsInserted, "pruned", res.EventsPruned,
			"took", time.Since(start).Round(time.Millisecond))
		return err
	})
}

func runPrune(ctx context.Context, log *slog.Logger) error {
	days, err := retentionDays()
	if err != nil {
		return err
	}
	if days == 0 {
		return fmt.Errorf("RETENTION_DAYS=0: la purga está desactivada")
	}
	return withStore(ctx, func(st store.Store) error {
		n, err := st.PruneEvents(ctx, time.Now().AddDate(0, 0, -days))
		if err == nil {
			log.Info("purga terminada", "deleted", n, "older_than_days", days)
		}
		return err
	})
}

func runProjects(ctx context.Context) error {
	token, err := mustEnv("BUGSNAG_TOKEN")
	if err != nil {
		return err
	}
	c := client.New(token)
	orgs, err := c.Organizations(ctx)
	if err != nil {
		return err
	}
	for _, o := range orgs {
		fmt.Printf("%v [%v]\n", o["name"], o["id"])
		projects, err := c.OrganizationProjects(ctx, fmt.Sprint(o["id"]))
		if err != nil {
			return err
		}
		for _, p := range projects {
			fmt.Printf("  %v [%v]\n", p["name"], p["id"])
		}
	}
	return nil
}

func withStore(ctx context.Context, fn func(store.Store) error) error {
	url, err := mustEnv("DATABASE_URL")
	if err != nil {
		return err
	}
	st, err := store.NewPostgres(ctx, url)
	if err != nil {
		return err
	}
	defer st.Close()
	return fn(st)
}

func retentionDays() (int, error) {
	n, err := strconv.Atoi(envOr("RETENTION_DAYS", "180"))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("RETENTION_DAYS inválido: debe ser un número de días (0 = no purgar)")
	}
	return n, nil
}

func mustEnv(k string) (string, error) {
	v := os.Getenv(k)
	if v == "" {
		return "", fmt.Errorf("falta la variable %s", k)
	}
	return v, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envBool(k string) bool {
	b, _ := strconv.ParseBool(os.Getenv(k))
	return b
}
