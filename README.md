# bugsnag-sync

![CI](https://github.com/reSTART-Labs/bugsnag-sync/actions/workflows/ci.yml/badge.svg)

Copia los errores de Bugsnag a una base Postgres propia, para verlos desde otra app (un
backoffice, un dashboard interno) sin entrar a Bugsnag. Corre, sincroniza y termina: está
pensado para un cron (Railway, Kubernetes, crontab).

También trae el exporter original a archivos JSON/CSV (`bugsnag-sync export`). Es un
fork de [xljones/bugsnag-exporter](https://github.com/xljones/bugsnag-exporter).

## Comandos

| Comando | Qué hace |
|---|---|
| `sync` | Baja los grupos y las ocurrencias recientes, los guarda sin duplicar, purga las viejas y anota la corrida. Corre `migrate` antes |
| `migrate` | Crea o actualiza las tablas del esquema `bugsnag`. Es idempotente |
| `prune` | Borra las ocurrencias más antiguas que `RETENTION_DAYS` (`sync` ya lo hace en cada corrida) |
| `projects` | Lista las organizaciones y proyectos que ve el token, con sus IDs |
| `export` | El exporter original a archivos (`bugsnag-sync export -h`). Llamarlo solo con flags, como antes, también funciona |

## Variables

| Variable | Por defecto | |
|---|---|---|
| `BUGSNAG_TOKEN` | — | *Personal Auth Token* ([My account → Personal auth tokens](https://app.bugsnag.com/settings/my-account)), no la API key del proyecto. Para un cron, mejor el de un **usuario dedicado**: si rotas el tuyo, el sync se cae |
| `BUGSNAG_PROJECT_IDS` | — | **Obligatoria.** IDs separados por coma. Un token personal ve todas las organizaciones de su usuario, así que nunca se copia "todo lo que se vea" |
| `DATABASE_URL` | — | Postgres donde guardar |
| `SYNC_SINCE` | `2h` | Ocurrencias de esta ventana en cada corrida. Más larga que el intervalo del cron, para que una corrida fallida no deje huecos (las repetidas se ignoran) |
| `SYNC_GROUPS_SINCE` | `30d` | Los grupos vistos en esta ventana se refrescan: estado (resuelto en Bugsnag), totales |
| `RETENTION_DAYS` | `180` | Días que se guardan las ocurrencias. `0` = no purgar. Los grupos se quedan siempre |
| `KEEP_IP` | `false` | Por defecto se quitan las IP del JSON (`clientIp`, `X-Forwarded-For` y similares, en cualquier nivel), y también el `user.id` cuando es una IP: Bugsnag lo llena con la IP si la app no informa un usuario |
| `SYNC_TIMEOUT` | `10m` | Tiempo máximo de una corrida |

Se leen del entorno o de un `.env` en el directorio actual (el entorno tiene prioridad).
Ver `.env.example`.

## Tablas (esquema `bugsnag`)

| Tabla | Una fila por | Escritura |
|---|---|---|
| `projects` | proyecto de Bugsnag | se actualiza |
| `error_groups` | error agrupado: clase, mensaje, contexto, severidad, estado, ambientes, primera y última vez, ocurrencias y usuarios totales, link a Bugsnag (`html_url`), JSON | se actualiza: es una copia de Bugsnag |
| `error_events` | ocurrencia: fecha, grupo, ambiente, versión, URL, navegador, sistema operativo, `user_id`, clase y mensaje, JSON completo (sin IP) | solo se agrega; la purga borra las viejas |
| `sync_runs` | corrida: inicio, fin, `ok`, contadores, `error` si falló | se agrega y se cierra |
| `schema_migrations` | migración aplicada | la maneja `migrate` |

Las migraciones están en `pkg/store/migrations/` y van embebidas en el binario.

Consultas típicas:

```sql
-- ¿Funciona el sync? (avisar si la última falló o tiene más de 2 horas)
SELECT ok, finished_at, error FROM bugsnag.sync_runs ORDER BY started_at DESC LIMIT 1;

-- Errores con ocurrencias en los últimos 7 días
SELECT g.error_class, g.message, g.status, count(*) AS n, count(DISTINCT e.user_id) AS usuarios
FROM bugsnag.error_events e JOIN bugsnag.error_groups g ON g.id = e.error_id
WHERE e.received_at > now() - interval '7 days'
GROUP BY g.id ORDER BY n DESC;
```

### Permisos mínimos

`sync` necesita crear y escribir sus tablas, nada más. Si la base es compartida, crea un rol
propio dueño solo del esquema `bugsnag` (así `migrate` no necesita `CREATE` en la base) y
dale lectura a quien consulte:

```sql
CREATE ROLE errors_sync LOGIN PASSWORD '...';
CREATE SCHEMA bugsnag AUTHORIZATION errors_sync;
-- Lectura para la app que muestra los errores (después del primer migrate):
GRANT USAGE ON SCHEMA bugsnag TO mi_app;
GRANT SELECT ON ALL TABLES IN SCHEMA bugsnag TO mi_app;
ALTER DEFAULT PRIVILEGES FOR ROLE errors_sync IN SCHEMA bugsnag GRANT SELECT ON TABLES TO mi_app;
```

## Correrlo

**Docker** (imagen en GHCR, `linux/amd64` y `linux/arm64`):

```sh
docker run --rm --env-file .env ghcr.io/restart-labs/bugsnag-sync:1 sync
```

**Railway:** servicio nuevo desde la imagen `ghcr.io/restart-labs/bugsnag-sync:1`, con las
variables de arriba y un *Cron Schedule* (Settings → Cron Schedule), por ejemplo `0 * * * *`
(cada hora). El comando por defecto de la imagen es `sync`; el contenedor termina al acabar.

**Binario:** descárgalo del último release (Mac, Linux, Windows) o compílalo:

```sh
go build -o bugsnag-sync .
cp .env.example .env    # y completa las variables
./bugsnag-sync projects # para encontrar los IDs
./bugsnag-sync sync
```

Para la primera carga, una ventana larga: `SYNC_SINCE=30d ./bugsnag-sync sync`.

**Volumen de llamadas:** cada proyecto hace 1 llamada por el proyecto, 1 por cada 100 grupos
y 1 por cada 100 ocurrencias. El límite de Bugsnag es por minuto; ante un 429 espera lo que
pida `Retry-After` (o 60 s) y reintenta, hasta 5 veces por página.

## Tests

Los de Postgres corren solo si hay `TEST_DATABASE_URL` (CI levanta uno). Cada test crea
una base nueva y la borra al terminar.

```sh
docker run -d --rm --name bugsnag-sync-pg -e POSTGRES_PASSWORD=test -p 127.0.0.1:55432:5432 postgres:16-alpine
TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55432/postgres?sslmode=disable' go test ./...
docker rm -f bugsnag-sync-pg
```

## Release

```sh
git tag v1.0.0 && git push origin v1.0.0
```

El workflow `release.yml` publica la imagen `ghcr.io/restart-labs/bugsnag-sync` (tags `1.0.0`,
`1.0` y `1`) y los binarios en el release de GitHub. La primera vez, el paquete de GHCR queda
privado: hazlo público en GitHub (Packages → bugsnag-sync → Package settings) o dale a Railway
credenciales para leerlo.

## Export a archivos (el exporter original)

```sh
# Errores de un proyecto en producción de los últimos 7 días
./bugsnag-sync export --project-id PROJECT_ID --since 7d --release-stage production --no-warn

# Ocurrencias (con stacktrace y metadata) de un error puntual
./bugsnag-sync export --project-id PROJECT_ID --error-id ERROR_ID --events --since 7d --no-warn

# --csv para CSV en vez de JSON; -h para todas las opciones
```

Los archivos quedan en `./data/<project_id>/` con fecha y hora en el nombre.

Cambios respecto al original:

- Ya no reporta sesiones/errores al proyecto Bugsnag del autor original (traía una API key fija).
- Paginación correcta: sigue el link `rel="next"` aunque el header `Link` traiga `prev` primero.
- Reintenta tras un 429 también al pedir objetos individuales; sin `Retry-After` espera 60 s.
- Envía `X-Version: 2` y pide `per_page=100`.
- `--since` y `--release-stage` como atajos de filtros; `--csv` ahora sí escribe el CSV.
