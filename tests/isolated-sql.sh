#!/usr/bin/env bash
# Requires the two local images from the recovery workflow.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
maria=
pg=
cleanup() {
  if [[ -n "$pg" ]]; then docker stop "$pg" >/dev/null; fi
  if [[ -n "$maria" ]]; then docker stop "$maria" >/dev/null; fi
  rm -f "$work/sovrel" "$work/postgres-integration.sh" "$work/sql-integration.sh"
  rmdir "$work"
}
trap cleanup EXIT
cp tests/{postgres-integration,sql-integration}.sh "$work/"
CGO_ENABLED=0 GOOS=linux go build -mod=readonly -o "$work/sovrel" ./cmd/sovrel
chmod 755 "$work"
common=(--pull=never --rm --detach --network none -v "$work:/qa:ro")
maria=$(docker run "${common[@]}" -e MARIADB_ALLOW_EMPTY_ROOT_PASSWORD=1 mariadb:11.8.9 --skip-networking)
pg=$(docker run "${common[@]}" -e POSTGRES_HOST_AUTH_METHOD=trust postgres:17-alpine -c listen_addresses=)
for attempt in {1..90}; do
  if docker exec "$maria" sh -c 'grep -qx mariadbd /proc/1/comm && mariadb-admin -uroot ping' >/dev/null 2>&1 &&
     docker exec "$pg" sh -c 'grep -qx postgres /proc/1/comm && pg_isready -U postgres' >/dev/null 2>&1; then
    for mode in innodb mixed mixed-unlocked; do
      docker exec "$maria" sh /qa/sql-integration.sh mariadb /qa/sovrel socket "$mode"
    done
    docker exec -u postgres "$pg" sh /qa/postgres-integration.sh /qa/sovrel
    exit 0
  fi
  sleep 1
done
echo "Disposable database startup timed out" >&2
exit 1
