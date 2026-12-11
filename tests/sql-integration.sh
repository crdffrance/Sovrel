#!/bin/sh
# Run only inside a dedicated, network-isolated SQL test container.
# Usage: tests/sql-integration.sh mariadb|mysql /path/to/sovrel [defaults|socket] [innodb|mixed]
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
  innodb|mixed) ;;
  *) exit 2 ;;
esac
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
"$sovrel" keygen --private identity --public recipient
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
grep -F 'Database export complete for threatcenter in ' backup.log
grep -F 'Repository uploads for threatcenter took ' backup.log
original=$("$sovrel" snapshots | cut -f1)
if [ "$tables" = mixed ]; then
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
  "$sovrel" database set --consistency locked --lock-timeout 30s threatcenter
  "$sovrel" backup threatcenter 2>locked.log
  cat locked.log >&2
  grep -F 'Exporting threatcenter table "archived"...' locked.log
  grep -F 'Exporting threatcenter table "live"...' locked.log
  grep -F 'Database export complete for threatcenter in ' locked.log
  grep -F 'Repository uploads for threatcenter took ' locked.log
  db "$src" -e 'INSERT INTO archived VALUES (3, 0xAA); DELETE FROM live WHERE id=2;'
fi
"$sovrel" verify --full
snapshot=$("$sovrel" snapshots | sed -n '1s/[[:space:]].*//p')
"$sovrel" restore "$snapshot" --to "$work/files"
db "$restored" < "$work/files/threatcenter.sql"
test "$(db "$restored" -e 'SELECT GROUP_CONCAT(HEX(payload) ORDER BY id) FROM example')" = '0001FF80,DEADBEEF'
test "$(db "$restored" -e 'CALL count_rows()')" = 2
test "$(db "$restored" -e 'SELECT COUNT(*) FROM visible')" = 2
test "$(db "$restored" -e 'SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA=DATABASE()')" = 1
test "$(db "$restored" -e 'SELECT COUNT(*) FROM information_schema.EVENTS WHERE EVENT_SCHEMA=DATABASE()')" = 1
if [ "$tables" = mixed ]; then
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
  test -z "$(find "$work/cache" -name '.sovrel-sql-*' -print)"
fi
printf '%s\n' "$engine $mode $tables dump and fresh import verified"
