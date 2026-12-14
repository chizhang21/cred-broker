#!/usr/bin/env bash
# Run real OIDC providers on loopback only. No published ports or external users.
set -euo pipefail
umask 077
work=$(mktemp -d)
containers=()
cleanup() {
  local rc=$?
  for ((i=${#containers[@]}-1; i>=0; i--)); do
    docker stop -t 2 "${containers[i]}" >/dev/null || rc=1
  done
  rm -rf "$work"
  return "$rc"
}
trap cleanup EXIT
bash hack/test-certs.sh "$work"
mkdir "$work/lab" "$work/dex"
cp deploy/openbao.hcl deploy/postgres-runtime.sql "$work"/{server.crt,server.key,ca.crt} "$work/lab/"
# Cookies are scoped by host, so Dex uses a separate loopback address.
openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=issuer \
  -keyout "$work/dex/server.key" -out "$work/dex.csr" 2>/dev/null
printf 'extendedKeyUsage=serverAuth\nsubjectAltName=IP:127.0.0.2\n' > "$work/dex.ext"
openssl x509 -req -in "$work/dex.csr" -CA "$work/ca.crt" -CAkey "$work/ca.key" -CAcreateserial \
  -days 1 -extfile "$work/dex.ext" -out "$work/dex/server.crt"
CGO_ENABLED=0 go build -o "$work/lab/broker" ./cmd/cred-broker
CGO_ENABLED=0 go test -c -o "$work/lab/probe" ./integration
pg=$(docker run --rm -d --network=none --tmpfs /var/lib/postgresql/data \
  -e POSTGRES_HOST_AUTH_METHOD=trust postgres:17.6-alpine)
containers+=("$pg")
bao=$(docker run --rm -d --network="container:$pg" -e BAO_DEV_ROOT_TOKEN_ID=lab-only \
  -e BAO_DEV_LISTEN_ADDRESS=127.0.0.1:8200 openbao/openbao:2.5.0 server -dev)
containers+=("$bao")
flags=(--network="container:$pg" --read-only --tmpfs /tmp --cap-drop=ALL \
  --security-opt=no-new-privileges --user "$(id -u):$(id -g)")
for port in 5556 5557; do
  sed "s/DEX_PORT/$port/g" integration/testdata/oidc-dex.yaml > "$work/dex/$port.yaml"
  dex=$(docker run --rm -d --log-driver=none "${flags[@]}" -v "$work/dex:/dex:ro" --entrypoint dex \
    ghcr.io/dexidp/dex:v2.43.1 serve "/dex/$port.yaml")
  containers+=("$dex")
done
docker run --rm "${flags[@]}" -v "$work/lab:/lab:ro" --entrypoint /lab/probe \
  -e SSL_CERT_FILE=/lab/ca.crt -e BROKER_BIN=/lab/broker -e BROKER_LAB=1 -e OIDC_LAB=1 \
  cr.agentgateway.dev/agentgateway:v1.7.0 -test.v -test.run '^TestOIDC$' -test.timeout=70s
