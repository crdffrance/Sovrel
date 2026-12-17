#!/bin/sh
# Run only inside a dedicated, network-isolated SQL test container.
# Usage: tests/sql-integration.sh mariadb|mysql /path/to/sovrel [defaults|socket] [innodb|mixed|mixed-unlocked]
set -eu
engine=${1:?}
sovrel=${2:?}
mode=${3:-defaults}
tables=${4:-innodb}
case "$engine" in
  mysql|mariadb) ;;
  *) exit 2 ;;
esac
case "$mode" in
  defaults|socket) ;;
  *) exit 2 ;;
esac
case "$tables" in
  innodb|mixed|mixed-unlocked) ;;
  *) exit 2 ;;
esac
if [ "$tables" = mixed-unlocked ] && [ "$mode" != socket ]; then exit 2; fi
umask 077
work=$(mktemp -d)
cd "$work"
export SOVREL_CONFIG="$work/config.yaml"
printf '%s\n' '[client]' 'user=root' 'protocol=socket' > sql.cnf
db() {
  if [ "$mode" = socket ]; then
    "$engine" --no-defaults --protocol=socket --batch --skip-column-names "$@"
  else
    "$engine" --defaults-file="$work/sql.cnf" --batch --skip-column-names "$@"
  fi
}
# Random database names prevent reuse of any pre-existing database.
suffix=$(basename "$work" | tr -cd '[:alnum:]')
src="sovrel_src_$suffix"
restored="sovrel_restore_$suffix"
db -e "CREATE DATABASE $src; CREATE DATABASE $restored;"
db "$src" <<'SQL'
CREATE TABLE example (id INTEGER PRIMARY KEY, payload VARBINARY(32)) ENGINE=InnoDB;
INSERT INTO example VALUES (1, X'0001FF80'), (2, X'DEADBEEF');
CREATE VIEW visible AS SELECT id FROM example;
CREATE TRIGGER normalize BEFORE INSERT ON example FOR EACH ROW SET NEW.id=ABS(NEW.id);
CREATE PROCEDURE count_rows() SELECT COUNT(*) FROM example;
CREATE EVENT future_task ON SCHEDULE AT CURRENT_TIMESTAMP + INTERVAL 1 YEAR DO SELECT 1;
SQL
head -c 32 /dev/urandom > secret
"$sovrel" keygen --private "$work/identity" --public "$work/recipient"
db_spec="database: {engine: $engine, name: $src}"
if [ "$mode" = defaults ]; then
  db_spec="database: {engine: $engine, name: $src, defaults_file: $work/sql.cnf}"
fi
cat > config.yaml <<CONFIG
host: sql-qa
repository: {local_path: $work/store}
cache_dir: $work/cache
local_vault: $work/local
secret_file: $work/secret
recovery_public_key: $work/recipient
backups:
  - name: threatcenter
    $db_spec
    retention_days: 7
CONFIG
"$sovrel" init
"$sovrel" backup threatcenter 2>backup.log
cat backup.log >&2
grep -F 'Exporting threatcenter table "example"...' backup.log
grep -F 'Exported threatcenter table "example" in ' backup.log
grep -F 'Database export complete for threatcenter in ' backup.log
grep -F 'Repository uploads for threatcenter took ' backup.log
original=$("$sovrel" snapshots | cut -f1)
if [ "$tables" != innodb ]; then
  db "$src" <<'SQL'
CREATE TABLE archived (id INTEGER PRIMARY KEY, payload VARBINARY(32)) ENGINE=MyISAM;
INSERT INTO archived VALUES (1, X'00FF10'), (2, X'FADE');
CREATE TABLE live (id INTEGER PRIMARY KEY, payload VARBINARY(32)) ENGINE=MEMORY;
INSERT INTO live VALUES (1, X'001122'), (2, X'FF80FF');
SQL
  if "$sovrel" backup threatcenter > transaction.log 2>&1; then
    printf '%s\n' 'The transaction-only backup unexpectedly accepted non-InnoDB tables.' >&2
    exit 1
  fi
  grep -F 'non-InnoDB tables' transaction.log
  test "$("$sovrel" snapshots | cut -f1)" = "$original"
  if [ "$tables" = mixed-unlocked ]; then
    # Recreate the local job without a mode. Existing jobs and snapshots
    # keep their previous semantics, while new socket jobs allow mixed engines.
    "$sovrel" database remove threatcenter
    "$sovrel" database add --engine "$engine" --database "$src" threatcenter
    grep -F 'consistency: best-effort' config.yaml
    if [ "$engine" = mariadb ]; then
      db "$src" -e "CREATE TABLE batch_test (id INT PRIMARY KEY, payload MEDIUMTEXT) ENGINE=InnoDB; INSERT INTO batch_test SELECT seq,REPEAT(SHA2(seq,256),2048) FROM seq_1_to_128"
    fi
    db -e "SET GLOBAL log_output = 'TABLE'; TRUNCATE mysql.general_log; SET GLOBAL general_log = ON;"
    # Stand in for a separate exporter, using its own process and inode.
    if [ "$engine" = mariadb ]; then
      printf '\nsql_export_lock: %s/export.lock\n' "$work" >>config.yaml
      exec 9>export.lock
      flock -x 9
      "$sovrel" backup threatcenter 9>&- 2>mixed.log &
      queued=$!
      for attempt in $(seq 1 100); do
        if grep -Fq 'Waiting for another SQL export' mixed.log; then break; fi
        sleep 0.1
      done
      grep -F 'Waiting for another SQL export' mixed.log
      test "$(db -e "SELECT COUNT(*) FROM mysql.general_log WHERE command_type = 'Query' AND argument LIKE 'SELECT DISTINCT COALESCE(UPPER(ENGINE)%'")" = 0
      exec 9>&-
      wait "$queued" || { cat mixed.log >&2; exit 1; }
      grep -F 'SQL export queue wait' mixed.log
    elif ! "$sovrel" backup threatcenter 2>mixed.log; then
      cat mixed.log >&2
      exit 1
    fi
    db -e "SET GLOBAL general_log = OFF;"
    test "$(db -e "SELECT COUNT(*) FROM mysql.general_log WHERE command_type = 'Query' AND UPPER(argument) REGEXP '^([[:space:]]*FLUSH|[[:space:]]*LOCK[[:space:]]+TABLES)'")" = 0
    grep -F 'without a global SQL read lock' mixed.log
    grep -F 'Encrypted SQL staging file for threatcenter' mixed.log
    grep -F 'SQL data for threatcenter' mixed.log
  else
    "$sovrel" database set --consistency locked --lock-timeout 30s threatcenter
    "$sovrel" backup threatcenter 2>mixed.log
  fi
  cat mixed.log >&2
  grep -F 'Exporting threatcenter table "archived"...' mixed.log
  grep -F 'Exporting threatcenter table "live"...' mixed.log
  grep -F 'Database export complete for threatcenter in ' mixed.log
  grep -F 'Repository uploads for threatcenter took ' mixed.log
  db "$src" -e 'INSERT INTO archived VALUES (3, 0xAA); DELETE FROM live WHERE id=2;'
fi
"$sovrel" verify --full
snapshot=$("$sovrel" snapshots | sed -n '1s/[[:space:]].*//p')
"$sovrel" restore "$snapshot" --to "$work/files"
db "$restored" < "$work/files/threatcenter.sql"
if [ "$tables" = mixed-unlocked ] && [ "$engine" = mariadb ]; then
  test "$(db "$restored" -e 'SELECT COUNT(*) FROM batch_test WHERE BINARY payload=BINARY REPEAT(SHA2(id,256),2048)')" = 128
fi
test "$(db "$restored" -e 'SELECT GROUP_CONCAT(HEX(payload) ORDER BY id) FROM example')" = '0001FF80,DEADBEEF'
test "$(db "$restored" -e 'CALL count_rows()')" = 2
test "$(db "$restored" -e 'SELECT COUNT(*) FROM visible')" = 2
test "$(db "$restored" -e 'SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA=DATABASE()')" = 1
test "$(db "$restored" -e 'SELECT COUNT(*) FROM information_schema.EVENTS WHERE EVENT_SCHEMA=DATABASE()')" = 1
if [ "$tables" != innodb ]; then
  test "$(db "$restored" -e 'SELECT GROUP_CONCAT(HEX(payload) ORDER BY id) FROM archived')" = '00FF10,FADE'
  test "$(db "$restored" -e 'SELECT GROUP_CONCAT(HEX(payload) ORDER BY id) FROM live')" = '001122,FF80FF'
  test "$(db "$restored" -e "SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='archived'")" = MyISAM
  test "$(db "$restored" -e "SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='live'")" = MEMORY
  "$sovrel" restore "$original" --to "$work/previous"
  previous="sovrel_previous_$suffix"
  db -e "CREATE DATABASE $previous;"
  db "$previous" < "$work/previous/threatcenter.sql"
  test "$(db "$previous" -e 'SELECT GROUP_CONCAT(HEX(payload) ORDER BY id) FROM example')" = '0001FF80,DEADBEEF'
  test "$(db "$previous" -e 'SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE="BASE TABLE"')" = 1
  test -z "$(find "$work/cache" -name 'sql-*.pending*' -print)"
fi
if [ "$mode" = socket ]; then
  "$sovrel" database add --engine "$engine" --database "$src" --table example one
  "$sovrel" backup one
  snapshot=$("$sovrel" snapshots | awk '$4=="one" {print $1;exit}')
  "$sovrel" restore "$snapshot" --to "$work/files-one"
  single="sovrel_single_$suffix"
  db -e "CREATE DATABASE $single;"
  db "$single" < "$work/files-one/one.sql"
  test "$(db "$single" -e 'SELECT GROUP_CONCAT(HEX(payload) ORDER BY id) FROM example')" = '0001FF80,DEADBEEF'
  test "$(db "$single" -e 'SHOW TABLES')" = 'example'
fi
printf '%s\n' "$engine $mode $tables dump and fresh import verified"
