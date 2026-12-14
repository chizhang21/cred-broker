#!/usr/bin/env bash
# Cold backup of an isolated pair. Both stores must be stopped before copying.
set -euo pipefail
umask 077
work=$(mktemp -d)
pg= bao=
stop_stores() {
  if [[ -n "$bao" ]]; then docker stop -t 20 "$bao" >/dev/null; bao=; fi
  if [[ -n "$pg" ]]; then docker stop -t 20 "$pg" >/dev/null; pg=; fi
}
cleanup() {
  set +e
  stop_stores
  rm -rf "$work"
}
trap cleanup EXIT
mkdir -p "$work/live"/{pg,bao} "$work"/{ca,restore,lab}
bash hack/test-certs.sh "$work/ca"
cp "$work/ca"/{ca.crt,server.crt,server.key} deploy/{openbao.hcl,postgres-runtime.sql} integration/testdata/recovery.hcl "$work/lab/"
openssl rand -hex 32 > "$work/lab/pg-password"
openssl rand -hex 32 > "$work/lab/runtime-password"
CGO_ENABLED=0 go test -c -o "$work/lab/probe" ./integration

common=(--rm --read-only --tmpfs /tmp --cap-drop=ALL --security-opt=no-new-privileges
        --user "$(id -u):$(id -g)" -v "$work/lab:/lab:ro")
start_stores() {
  pg=$(docker run -d "${common[@]}" --network=none --tmpfs /var/run/postgresql:mode=1777 \
    -v "$1/pg:/var/lib/postgresql/data" -e POSTGRES_PASSWORD_FILE=/lab/pg-password \
    -e POSTGRES_INITDB_ARGS=--auth-host=scram-sha-256 \
    postgres:17.6-alpine -c listen_addresses=127.0.0.1 -c ssl=on \
    -c ssl_cert_file=/lab/server.crt -c ssl_key_file=/lab/server.key)
  bao=$(docker run -d "${common[@]}" --network="container:$pg" \
    -v "$1/bao:/openbao/file" -e BAO_CACERT=/lab/ca.crt -e BAO_ADDR=https://127.0.0.1:8200 \
    --entrypoint /bin/bao openbao/openbao:2.5.0 server -config=/lab/recovery.hcl)
  for _ in {1..45}; do
    if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null &&
       docker exec "$bao" sh -c 'bao operator init -status >/dev/null 2>&1 || test $? -eq 2'; then
      return
    fi
    sleep 1
  done
  echo 'Recovery lab startup timed out' >&2
  return 1
}
# Keep the ephemeral unseal key and bootstrap token outside the snapshot,
# process arguments and test logs. Only the limited token reaches the probe.
admin() {
  jq -er '.root_token' <<<"$keys" |
    docker exec -i "$bao" sh -c 'read -r BAO_TOKEN; export BAO_TOKEN; exec bao "$@"' -- "$@"
}
probe() {
  jq -c '{key: .unseal_keys_b64[0]}' <<<"$keys" |
    docker exec -i "$bao" bao write -format=json sys/unseal - |
    jq -e '.data.sealed == false' >/dev/null
  if [[ "$1" == seed ]]; then
    admin secrets enable -path=secret kv-v2
    admin policy write cred-broker /lab/openbao.hcl
  fi
  admin token create -format=json -no-default-policy -policy=cred-broker -ttl=5m |
    jq -er '.auth.client_token' |
    docker run -i "${common[@]}" --network="container:$pg" -e SSL_CERT_FILE=/lab/ca.crt \
      -e RECOVERY_PHASE="$1" --entrypoint /lab/probe postgres:17.6-alpine \
      -test.run '^TestRecovery$' -test.v -test.timeout=45s
}

start_stores "$work/live"
keys=$(docker exec "$bao" bao operator init -key-shares=1 -key-threshold=1 -format=json)
probe seed
stop_stores
start_stores "$work/live"
probe restart
stop_stores
tar -C "$work/live" -cf "$work/cold.tar" pg bao
tar -C "$work/restore" -xf "$work/cold.tar"
start_stores "$work/restore"
probe restore
