#!/bin/sh
set -eu

psql --set=ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname=postgres \
  --set=app_password="$INTERVALIS_DB_PASSWORD" <<'SQL'
CREATE ROLE intervalis LOGIN PASSWORD :'app_password';
CREATE DATABASE intervalis OWNER intervalis;
REVOKE ALL ON DATABASE intervalis FROM PUBLIC;
GRANT CONNECT ON DATABASE intervalis TO intervalis;
SQL
