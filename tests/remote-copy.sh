#!/usr/bin/env bash
# Run only against disposable loopback servers with newly generated test credentials.
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
stage=$(mktemp -d)
pid=
cleanup() {
  if [[ -n "$pid" ]];then kill "$pid" 2>/dev/null || true;wait "$pid" || true;fi
  rm -rf -- "$stage"
}
trap cleanup EXIT
go build -mod=readonly -o "$stage/sovrel" ./cmd/sovrel
cd "$stage"
export SOVREL_CONFIG="$PWD/config.yaml"
mkdir -p fixtures
rclone version |head -1
ssh-keygen -q -t ed25519 -N '' -f host
ssh-keygen -q -t ed25519 -N '' -f user
cat >tls.cnf <<'CONF'
[req]
distinguished_name=dn
x509_extensions=ext
prompt=no
[dn]
CN=localhost
[ext]
subjectAltName=IP:127.0.0.1
basicConstraints=critical,CA:TRUE
keyUsage=digitalSignature,keyEncipherment,keyCertSign
extendedKeyUsage=serverAuth
CONF
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -config tls.cnf -keyout tls.key -out tls.crt 2>/dev/null
for kind in sftp webdav;do
 port=$(python3 -c 'import socket; s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
 target="127.0.0.1:$port"
 ca=''
 if [[ "$kind" = sftp ]];then
   printf '[127.0.0.1]:%s %s\n' "$port" "$(cat host.pub)" >known
   cat >profile <<CONF
[sovrel]
type = sftp
host = 127.0.0.1
port = $port
user = qa
key_file = $PWD/user
known_hosts_file = $PWD/known
CONF
   rclone serve sftp "$PWD/fixtures" --config /dev/null --addr "$target" --key "$PWD/host" --authorized-keys "$PWD/user.pub" >server.log 2>&1 &
 else
   ca="ca_file: $PWD/tls.crt"
   cat >profile <<CONF
[sovrel]
type = webdav
url = https://$target
vendor = other
CONF
   rclone serve webdav "$PWD/fixtures" --addr "$target" --config /dev/null --cert "$PWD/tls.crt" --key "$PWD/tls.key" >server.log 2>&1 &
 fi
 pid=$!
 sleep 1
 kill -0 "$pid" || { cat server.log;exit 1; }
 mkdir "$kind" "$kind/src"
 dd if=/dev/urandom of="$kind/src/hello world.txt" bs=1024 count=500 2>/dev/null
 head -c 32 /dev/urandom > "$kind/secret"
 ./sovrel keygen --private "$PWD/$kind/key" --public "$PWD/$kind/pub"
 cat >config.yaml <<CONF
host: disposable
repository: {local_path: $PWD/$kind/main}
cache_dir: $PWD/$kind/cache
local_vault: $PWD/$kind/vault
secret_file: $PWD/$kind/secret
recovery_public_key: $PWD/$kind/pub
backups:
  - name: test
    roots:
      - name: source
        path: $PWD/$kind/src
CONF
 ./sovrel init
 ./sovrel backup test
 args=(--provider "$kind" --profile "$PWD/profile" --prefix "$kind")
 if [[ -n "$ca" ]];then args+=(--ca-file "$PWD/tls.crt");fi
 ./sovrel replica test-remote "${args[@]}"
 ./sovrel replica add-remote "${args[@]}"
 ./sovrel replica sync
 echo edit >> "$kind/src/hello world.txt"
 ./sovrel backup test
 mv "$kind/main" "$kind/offline"
 ./sovrel replica verify
 ./sovrel --replica snapshots >points
 test "$(wc -l <points)" -eq 2
 ./sovrel --replica restore "$(awk 'NR==1 {print $1}' points)" --to "$PWD/$kind/restored"
 cmp "$kind/src/hello world.txt" "$kind/restored/source/hello world.txt"
 test ! -e "$kind/main"
 mv "$kind/offline" "$kind/main"
 printf 'mismatch' > "fixtures/$kind/repo/recovery-v1"
 if ./sovrel replica sync >bad.log 2>&1;then exit 1;fi
 test "$(cat "fixtures/$kind/repo/recovery-v1")" = mismatch
 kill "$pid"
 wait "$pid" || true
 pid=
 echo "$kind OK"
done
