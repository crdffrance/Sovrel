#!/bin/sh
# Only run in a disposable, offline PostgreSQL container as the postgres user.
set -eu
sovrel=${1:?}
umask 077
work=$(mktemp -d)
cd "$work"
export SOVREL_CONFIG="$work/config.yaml"
src=qa_$(basename "$work"|tr -cd '[:alnum:]')
createdb "$src"
psql -X -v ON_ERROR_STOP=1 "$src" <<'SQL'
CREATE TABLE example(id integer primary key, data text);
INSERT INTO example SELECT i,repeat(md5(i::text),20) FROM generate_series(1,40000) i;
CREATE TABLE other(id integer primary key);
INSERT INTO other VALUES (5);
SQL
"$sovrel" database discover postgresql | grep -Fx "$src"
head -c 32 /dev/urandom > secret
"$sovrel" keygen --private "$work/key" --public "$work/recipient"
cat > config.yaml <<CONFIG
host: pg-qa
repository: {local_path: $work/store}
cache_dir: $work/cache
local_vault: $work/local
secret_file: $work/secret
recovery_public_key: $work/recipient
backups:
  - name: whole
    database: {engine: postgresql, name: $src}
CONFIG
"$sovrel" init
"$sovrel" database add --engine postgresql --database "$src" --table example one
for job in whole one; do
 "$sovrel" backup "$job"
 id=$("$sovrel" snapshots | awk -v j="$job" '$4==j {print $1;exit}')
 "$sovrel" verify --full
 "$sovrel" restore "$id" --to "$work/files-$job"
 restored=${src}_$job
 createdb "$restored"
 psql -X -v ON_ERROR_STOP=1 "$restored" < "$work/files-$job/$job.sql"
 query='SELECT md5(string_agg(data, chr(10) ORDER BY id)) FROM example'
 test "$(psql -XAt "$restored" -c "$query")" = "$(psql -XAt "$src" -c "$query")"
 count=$(psql -XAt "$restored" -c "SELECT count(*) FROM pg_tables WHERE schemaname='public'")
 if [ "$job" = whole ]; then test "$count" = 2; else test "$count" = 1; fi
done
echo 'PostgreSQL full and single-table round trips verified'
