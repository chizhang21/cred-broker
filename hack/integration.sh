#!/usr/bin/env bash
set -euo pipefail
work=$(mktemp -d)
cleanup() {
  if [[ -n "${bao:-}" ]]; then docker stop -t 2 "$bao" >/dev/null; fi
  if [[ -n "${pg:-}" ]]; then docker stop -t 2 "$pg" >/dev/null; fi
  rm -rf "$work"
}
trap cleanup EXIT
bash hack/test-certs.sh "$work"
cp deploy/openbao.hcl deploy/postgres-runtime.sql integration/testdata/gateway.yaml "$work/"
CGO_ENABLED=0 go build -o "$work/broker" ./cmd/cred-broker
CGO_ENABLED=0 go test -c -o "$work/probe" ./integration
network=none
args=()
if [[ ${1:-} == standalone ]]; then
  args+=('-test.run=^(TestLocalGateway|TestManagement)$/^sqlite-file$')
else
  # All processes share a network namespace containing only loopback.
  pg=$(docker run --rm -d --network=none --tmpfs /var/lib/postgresql/data \
    -e POSTGRES_HOST_AUTH_METHOD=trust postgres:17.6-alpine)
  bao=$(docker run --rm -d --network="container:$pg" -e BAO_DEV_ROOT_TOKEN_ID=lab-only \
    -e BAO_DEV_LISTEN_ADDRESS=127.0.0.1:8200 openbao/openbao:2.5.0 server -dev)
  network="container:$pg"
fi
docker run --rm --network="$network" --read-only --tmpfs /tmp --cap-drop=ALL --security-opt=no-new-privileges \
  --tmpfs "/run/cred-broker:uid=$(id -u),gid=$(id -g),mode=0700" \
  --user "$(id -u):$(id -g)" -v "$work:/lab:ro" --entrypoint /lab/probe -e GATEWAY_BIN=/app/agentgateway \
  -e SSL_CERT_FILE=/lab/ca.crt -e BROKER_BIN=/lab/broker -e BROKER_LAB=1 -e STORAGE_MATRIX=1 cr.agentgateway.dev/agentgateway:v1.7.0 -test.v -test.timeout=180s "${args[@]}"
