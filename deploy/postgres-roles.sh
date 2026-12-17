#!/bin/sh
# One-shot Postgres bootstrap: create/refresh a least-privilege application role
# and hand schema/public object ownership to it. Run with superuser credentials
# (only this job and the postgres container see the superuser password); the
# BLADE control plane connects as POSTGRES_APP_USER instead.
set -eu

APP_USER="${POSTGRES_APP_USER:-blade_app}"
APP_PASSWORD="${POSTGRES_APP_PASSWORD:?请在 .env 设置 POSTGRES_APP_PASSWORD（应用账号密码，勿与超级用户密码相同）}"
case "$APP_USER" in
  ''|*[!a-zA-Z0-9_]*|[0-9]*) echo "POSTGRES_APP_USER 非法: $APP_USER" >&2; exit 2 ;;
esac

export PGHOST="${PGHOST:-postgres}"
export PGPORT="${PGPORT:-5432}"
export PGUSER="${POSTGRES_SUPERUSER:-${POSTGRES_USER:-blade}}"
export PGPASSWORD="${POSTGRES_SUPERUSER_PASSWORD:-${POSTGRES_PASSWORD:?缺少 POSTGRES_PASSWORD}}"
export PGDATABASE="${POSTGRES_DB:-blade}"

psql -v ON_ERROR_STOP=1 -v appuser="$APP_USER" -v apppwd="$APP_PASSWORD" <<'SQL'
SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD %L', :'appuser', :'apppwd')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'appuser') \gexec
SELECT format('ALTER ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD %L', :'appuser', :'apppwd') \gexec

-- pg_trgm needs superuser to create; create it once here so the application role
-- never needs superuser during schema migrations.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

ALTER SCHEMA public OWNER TO :"appuser";
GRANT ALL ON SCHEMA public TO :"appuser";
SELECT format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), :'appuser') \gexec

-- Existing objects (upgrading an old volume): transfer ownership so future
-- migrations run by the app role can ALTER them. Extension-owned objects stay
-- owned by the extension/superuser.
SELECT format('ALTER TABLE %I.%I OWNER TO %I', n.nspname, c.relname, :'appuser')
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
  AND pg_get_userbyid(c.relowner) <> :'appuser' \gexec

SELECT format('ALTER SEQUENCE %I.%I OWNER TO %I', n.nspname, c.relname, :'appuser')
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind = 'S'
  AND pg_get_userbyid(c.relowner) <> :'appuser' \gexec

SELECT format('ALTER VIEW %I.%I OWNER TO %I', n.nspname, c.relname, :'appuser')
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind = 'v'
  AND pg_get_userbyid(c.relowner) <> :'appuser' \gexec

SELECT format('ALTER MATERIALIZED VIEW %I.%I OWNER TO %I', n.nspname, c.relname, :'appuser')
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind = 'm'
  AND pg_get_userbyid(c.relowner) <> :'appuser' \gexec

SELECT format('ALTER FUNCTION %s OWNER TO %I', p.oid::regprocedure, :'appuser')
FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname = 'public' AND pg_get_userbyid(p.proowner) <> :'appuser'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = p.oid AND d.deptype = 'e') \gexec

SELECT format('ALTER TYPE %I.%I OWNER TO %I', n.nspname, t.typname, :'appuser')
FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
WHERE n.nspname = 'public' AND t.typtype IN ('e', 'd', 'r', 'm')
  AND pg_get_userbyid(t.typowner) <> :'appuser'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = t.oid AND d.deptype = 'e') \gexec

GRANT ALL ON ALL TABLES IN SCHEMA public TO :"appuser";
GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO :"appuser";
GRANT ALL ON ALL FUNCTIONS IN SCHEMA public TO :"appuser";
ALTER DEFAULT PRIVILEGES FOR ROLE :"appuser" IN SCHEMA public GRANT ALL ON TABLES TO :"appuser";
ALTER DEFAULT PRIVILEGES FOR ROLE :"appuser" IN SCHEMA public GRANT ALL ON SEQUENCES TO :"appuser";
ALTER DEFAULT PRIVILEGES FOR ROLE :"appuser" IN SCHEMA public GRANT ALL ON FUNCTIONS TO :"appuser";
SQL
