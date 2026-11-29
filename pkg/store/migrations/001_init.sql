-- Copia local de los errores de Bugsnag. Todo vive en el esquema `bugsnag`, que
-- este paquete maneja solo (no lo toca el ORM del proyecto que lo usa).

CREATE TABLE IF NOT EXISTS bugsnag.projects (
  id         text PRIMARY KEY,
  name       text NOT NULL DEFAULT '',
  slug       text NOT NULL DEFAULT '',
  html_url   text NOT NULL DEFAULT '',
  synced_at  timestamptz NOT NULL DEFAULT now()
);

-- Un grupo por error. Es una copia de Bugsnag: se actualiza en cada corrida.
CREATE TABLE IF NOT EXISTS bugsnag.error_groups (
  id              text PRIMARY KEY,
  project_id      text NOT NULL REFERENCES bugsnag.projects(id),
  error_class     text NOT NULL DEFAULT '',
  message         text NOT NULL DEFAULT '',
  context         text NOT NULL DEFAULT '',
  severity        text NOT NULL DEFAULT '',
  status          text NOT NULL DEFAULT '',
  release_stages  text[] NOT NULL DEFAULT '{}',
  first_seen      timestamptz,
  last_seen       timestamptz,
  events_total    bigint NOT NULL DEFAULT 0,
  users_total     bigint NOT NULL DEFAULT 0,
  html_url        text NOT NULL DEFAULT '',
  raw             jsonb NOT NULL,
  updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS error_groups_project_last_seen ON bugsnag.error_groups (project_id, last_seen DESC);

-- Una fila por ocurrencia. Solo se agrega (el id de Bugsnag evita duplicados) y
-- la purga borra las más antiguas que RETENTION_DAYS. Sin FK al grupo: una
-- ocurrencia puede llegar antes que su grupo.
CREATE TABLE IF NOT EXISTS bugsnag.error_events (
  id             text PRIMARY KEY,
  error_id       text NOT NULL,
  project_id     text NOT NULL,
  received_at    timestamptz NOT NULL,
  release_stage  text NOT NULL DEFAULT '',
  app_version    text NOT NULL DEFAULT '',
  url            text NOT NULL DEFAULT '',
  context        text NOT NULL DEFAULT '',
  severity       text NOT NULL DEFAULT '',
  unhandled      boolean NOT NULL DEFAULT false,
  error_class    text NOT NULL DEFAULT '',
  message        text NOT NULL DEFAULT '',
  browser        text NOT NULL DEFAULT '',
  os             text NOT NULL DEFAULT '',
  user_id        text,
  raw            jsonb NOT NULL,
  synced_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS error_events_error_received   ON bugsnag.error_events (error_id, received_at DESC);
CREATE INDEX IF NOT EXISTS error_events_project_received ON bugsnag.error_events (project_id, received_at DESC);
CREATE INDEX IF NOT EXISTS error_events_received         ON bugsnag.error_events (received_at);
CREATE INDEX IF NOT EXISTS error_events_user             ON bugsnag.error_events (user_id) WHERE user_id IS NOT NULL;

-- Una fila por corrida de sync: el backoffice avisa si la última falló o es vieja.
CREATE TABLE IF NOT EXISTS bugsnag.sync_runs (
  id               bigserial PRIMARY KEY,
  started_at       timestamptz NOT NULL DEFAULT now(),
  finished_at      timestamptz,
  ok               boolean,
  projects         integer NOT NULL DEFAULT 0,
  groups           integer NOT NULL DEFAULT 0,
  events_seen      integer NOT NULL DEFAULT 0,
  events_inserted  integer NOT NULL DEFAULT 0,
  events_pruned    integer NOT NULL DEFAULT 0,
  error            text
);
CREATE INDEX IF NOT EXISTS sync_runs_started ON bugsnag.sync_runs (started_at DESC);
