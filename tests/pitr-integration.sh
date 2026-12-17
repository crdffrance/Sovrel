#!/usr/bin/env bash
# Only the anonymous containers created here are used. No production sockets.
set -euo pipefail
cd "$(dirname "$0")/.."
engine=${1:-mariadb}
case "$engine" in
  mariadb) image=mariadb:11.8.9; auth=MARIADB_ALLOW_EMPTY_ROOT_PASSWORD=1;;
  mysql) image=${MYSQL_TEST_IMAGE:-mysql:8.4}; auth=MYSQL_ALLOW_EMPTY_PASSWORD=1;;
  *) exit 2;;
esac
stage=$(mktemp -d)
src=
dst=
cleanup() {
  if [[ -n "$src" ]]; then docker stop "$src" >/dev/null; fi
  if [[ -n "$dst" ]]; then docker stop "$dst" >/dev/null; fi
  rm -f "$stage/sovrel" "$stage/mysqlbinlog"
  rmdir "$stage"
}
trap cleanup EXIT
CGO_ENABLED=0 GOOS=linux go build -mod=readonly -o "$stage/sovrel" ./cmd/sovrel
if [[ "$engine" = mysql && -n "${MYSQLBINLOG_FIXTURE:-}" ]];then
  cp "$MYSQLBINLOG_FIXTURE" "$stage/mysqlbinlog"
fi
chmod 755 "$stage"
opts=(--pull=never --rm --detach --network none -e "$auth")
src=$(docker run "${opts[@]}" -v "$stage:/qa:ro" "$image" --skip-networking --server-id=177 --log-bin=qa-bin --binlog-format=ROW --binlog-checksum=CRC32)
dst=$(docker run "${opts[@]}" "$image" --skip-networking --skip-log-bin)
for id in "$src" "$dst"; do
  for attempt in {1..100}; do
    if docker exec "$id" sh -c 'grep -Eq "^(mysqld|mariadbd)$" /proc/1/comm' && docker exec "$id" "$engine" -uroot -e 'SELECT 1' >/dev/null 2>&1; then break; fi
    sleep 1
  done
  docker exec "$id" "$engine" -uroot -e 'SELECT VERSION()'
done
docker exec -i "$src" bash -se -- "$engine" <<'SCRIPT'
set -eu
engine=$1
if [[ "$engine" = mysql && -f /qa/mysqlbinlog ]];then
  cp /qa/mysqlbinlog /usr/local/bin/mysqlbinlog
  chmod 755 /usr/local/bin/mysqlbinlog
fi
db(){ "$engine" -uroot -N -B -e "$1"; }
umask 077
mkdir /tmp/pitr
cd /tmp/pitr
db "CREATE DATABASE billing; CREATE TABLE billing.items(id INTEGER PRIMARY KEY, label VARCHAR(60)); INSERT INTO billing.items VALUES (1,'original'); CREATE TABLE billing.large_base (payload LONGTEXT); INSERT INTO billing.large_base VALUES(REPEAT('x', 2097152));"
if [[ "$engine" = mysql ]]; then
  mysqldump -uroot --source-data=2 --single-transaction --set-gtid-purged=OFF --databases billing > original.sql
else
  mariadb-dump -uroot --master-data=2 --single-transaction --databases billing > original.sql
fi
export SOVREL_CONFIG=/tmp/pitr/config.yaml
s=/qa/sovrel
head -c 32 /dev/urandom > secret
"$s" keygen --private "$PWD/key" --public "$PWD/public"
cat >config.yaml <<CONF
host: pitr-test
repository: {local_path: $PWD/repository}
cache_dir: $PWD/cache
local_vault: $PWD/vault
secret_file: $PWD/secret
recovery_public_key: $PWD/public
backups: []
CONF
"$s" init
"$s" database add --engine "$engine" --database billing --pitr-base "$PWD/original.sql" --binlog-dir /var/lib/mysql billing-history
db "INSERT INTO billing.items VALUES(2,'first transaction')"
if "$s" backup billing-history >error.log 2>&1; then exit 1;fi
grep -F 'no closed binary logs' error.log
db 'FLUSH BINARY LOGS'
"$s" database check-binlogs billing-history
"$s" backup billing-history
id=$("$s" snapshots | awk 'NR==1 {print $1}')
db "INSERT INTO billing.items VALUES(5,'prior to cutoff')"
sleep 2
cutoff=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
sleep 1
db "INSERT INTO billing.items VALUES(3,'second transaction'); FLUSH BINARY LOGS; INSERT INTO billing.items VALUES(4,'active log');"
# A missing ordinary database would fail immediately if selected.
"$s" database add --engine "$engine" --database nonexistent regular
"$s" backup --binlogs --dry-run > selection
grep -F billing-history selection
if grep -F regular selection; then exit 1;fi
if "$s" database check-binlogs regular;then exit 1;fi
"$s" backup --binlogs > second.json
cat second.json
grep -E '"reused_bytes":[1-9]' second.json
# A deduplicated full scan would also reuse chunks. Require the second
# archive to avoid reading the two-megabyte baseline through the engine.
read_bytes=$(sed -n 's/.*"read_bytes":\([0-9][0-9]*\).*/\1/p' second.json)
test "$read_bytes" -lt 2097152
"$s" verify --full
second=$("$s" snapshots | awk 'NR==1 {print $1}')
test "$second" != "$id"
"$s" restore "$second" --to "$PWD/chain"
"$s" restore "$id" --to "$PWD/older"
replay(){ "$s" database replay --from "$PWD/chain" --to "$PWD/$1.sql" "${@:2}"; }
"$s" database replay --from "$PWD/older" --to "$PWD/older.sql" --latest-closed
replay timed --until "$cutoff"
replay latest --latest-closed
if replay timed --latest-closed;then exit 1;fi
if replay future --until 2099-01-01T00:00:00Z;then exit 1;fi
test ! -f future.sql
first=$(cd chain;ls qa-bin.* | head -1)
last=$(cd chain;ls qa-bin.* | tail -1)
test "$first" != "$last"
mv "chain/$first" hidden
if replay gap --latest-closed;then exit 1;fi
test ! -f gap.sql
mv hidden "chain/$first"
printf '\x55\x77\x33' | dd bs=1 count=3 seek=61 of="chain/$last" conv=notrunc
if replay corrupt --latest-closed;then exit 1;fi
test ! -f corrupt.sql
mkdir broken
cp "chain/$first" "chain/$last" broken/
cp "/var/lib/mysql/$(db 'SHOW BINARY LOGS' | tail -1 | cut -f1)" broken/
"$s" database add --engine "$engine" --database billing --pitr-base "$PWD/original.sql" --binlog-dir "$PWD/broken" damaged
if "$s" database check-binlogs damaged >check.log 2>&1;then exit 1;fi
grep -F CRC32 check.log
if "$s" backup damaged >failure.log 2>&1;then exit 1;fi
grep -F CRC32 failure.log
test "$("$s" snapshots | wc -l)" = 2
SCRIPT
for sample in older timed latest; do
  docker exec "$dst" "$engine" -uroot -e "DROP DATABASE IF EXISTS billing"
  docker exec "$src" cat "/tmp/pitr/$sample.sql" | docker exec -i "$dst" "$engine" --binary-mode -uroot
  result=$(docker exec "$dst" "$engine" -uroot -N -B -e 'SELECT GROUP_CONCAT(id ORDER BY id) FROM billing.items')
  test "$(docker exec "$dst" "$engine" -uroot -N -B -e "SELECT payload=REPEAT('x', 2097152) FROM billing.large_base")" = 1
  echo "$engine $sample rows $result"
  case "$sample" in
    older) test "$result" = '1,2';;
    timed) test "$result" = '1,2,5';;
    latest) test "$result" = '1,2,3,5';;
  esac
done
