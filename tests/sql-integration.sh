#!/bin/sh
# Run only inside a dedicated, network-isolated SQL test container.
# Usage: tests/sql-integration.sh mariadb|mysql /path/to/sovrel
set -eu
engine=${1:?}
sovrel=${2:?}
case "$engine" in
  mysql|mariadb) ;;
  *) exit 2 ;;
esac
umask 077
work=$(mktemp -d)
cd "$work"
printf '%s\n' '[client]' 'user=root' 'protocol=socket' > sql.cnf
db() { "$engine" --defaults-file="$work/sql.cnf" --batch --skip-column-names "$@"; }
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
cat > config.yaml <<CONFIG
host: sql-qa
repository: {local_path: $work/store}
cache_dir: $work/cache
local_vault: $work/local
secret_file: $work/secret
recovery_public_key: $work/recipient
backups:
  - name: database
    database: {engine: $engine, name: $src, defaults_file: $work/sql.cnf}
    retention_days: 7
CONFIG
"$sovrel" init
"$sovrel" backup --all
"$sovrel" verify --full
snapshot=$("$sovrel" snapshots | cut -f1)
"$sovrel" restore "$snapshot" --to "$work/files"
db "$restored" < "$work/files/database.sql"
test "$(db "$restored" -e 'SELECT GROUP_CONCAT(HEX(payload) ORDER BY id) FROM example')" = '0001FF80,DEADBEEF'
test "$(db "$restored" -e 'CALL count_rows()')" = 2
test "$(db "$restored" -e 'SELECT COUNT(*) FROM visible')" = 2
test "$(db "$restored" -e 'SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA=DATABASE()')" = 1
test "$(db "$restored" -e 'SELECT COUNT(*) FROM information_schema.EVENTS WHERE EVENT_SCHEMA=DATABASE()')" = 1
printf '%s\n' "$engine dump and fresh import verified"
