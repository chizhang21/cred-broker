#!/usr/bin/env bash
# Disposable browser lab. Only the management UI and Dex are published, on
# distinct loopback addresses. The standalone lab uses the image defaults.
set -euo pipefail
mode=${1:-external}
if [[ $# -gt 1 || ( "$mode" != external && "$mode" != standalone ) ]]; then
  echo 'Usage: bash hack/ui.sh [standalone]' >&2
  exit 2
fi
umask 077
work=$(mktemp -d)
containers=()
net=
pg=
cleanup() {
  local rc=$?
  for ((i=${#containers[@]}-1; i>=0; i--)); do
    docker stop -t 3 "${containers[i]}" >/dev/null || rc=1
  done
  if [[ -n "$net" ]]; then docker network rm "$net" >/dev/null || rc=1; fi
  rm -rf "$work"
  return "$rc"
}
trap cleanup EXIT
image=$(docker build --quiet .)
bash hack/test-certs.sh "$work"
mkdir "$work/lab"
cp "$work"/{server.key,server.crt,ca.crt} "$work/lab/"
sed 's/DEX_PORT/5556/g;s/https: 127.0.0.2/https: 0.0.0.0/' integration/testdata/oidc-dex.yaml >"$work/lab/dex.yaml"
echo '{"fc":["firecrawl_scrape","firecrawl_search","firecrawl_credit_usage"],"hidden":["hidden-operation"]}' >"$work/lab/tools.json"
net=$(docker network create "cred-broker-ui-$(openssl rand -hex 5)")
flags=(--rm --read-only --cap-drop ALL --security-opt=no-new-privileges --user "$(id -u):$(id -g)")
dex=$(docker run -d "${flags[@]}" --network "$net" -p 127.0.0.1:8443:8443 -p 127.0.0.2:5556:5556 \
  --log-driver=none -v "$work/lab:/dex:ro" --entrypoint dex \
  ghcr.io/dexidp/dex:v2.43.1 serve /dex/dex.yaml)
containers+=("$dex")
flags+=(--network="container:$dex")
if [[ $mode == standalone ]]; then
  mkdir "$work/data" "$work/keys"
  openssl rand -out "$work/keys/master" 32
  flags+=(-v "$work/data:/data" -v "$work/keys:/keys:ro" -e MASTER_KEY_FILE=/keys/master)
else
  pg=$(docker run -d --rm --network="container:$dex" --tmpfs /var/lib/postgresql/data \
    -e POSTGRES_HOST_AUTH_METHOD=trust postgres:17.6-alpine -c listen_addresses=127.0.0.1)
  containers+=("$pg")
  bao=$(docker run --rm -d --network="container:$dex" -e BAO_DEV_ROOT_TOKEN_ID=lab-only \
    -e BAO_DEV_LISTEN_ADDRESS=127.0.0.1:8200 openbao/openbao:2.5.0 server -dev)
  containers+=("$bao")
  admin() { docker exec -i -e BAO_TOKEN=lab-only -e BAO_ADDR=http://127.0.0.1:8200 "$bao" bao "$@"; }
  sql() { docker exec -i "$pg" psql -qAt -U postgres -v ON_ERROR_STOP=1; }
  for _ in {1..45}; do
    if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null && admin status >/dev/null 2>&1; then break; fi
    sleep 1
  done
  bootstrap() { docker run "${flags[@]}" -e 'DATABASE_URL=postgres://postgres@127.0.0.1/postgres?sslmode=disable' "$image" bootstrap-db; }
  if bootstrap 2>/dev/null; then echo 'bootstrap without the runtime role succeeded' >&2; exit 1; fi
  [[ $(sql <<<"SELECT to_regclass('public.users') IS NULL") == t ]]
  sql <<<'CREATE ROLE cred_broker_runtime LOGIN;'
  bootstrap
  sql <<'SQL'
INSERT INTO gateways VALUES ('okd-main','spiffe://lab/gateway'),('other','spiffe://lab/other');
INSERT INTO targets VALUES ('fc','okd-main','dedicated','Firecrawl','Personal',true),
  ('hidden','other','private','Other','Personal',false);
SQL
  if bootstrap 2>/dev/null; then echo 'bootstrap changed an existing database' >&2; exit 1; fi
  admin policy write cred-broker - < deploy/openbao.hcl
  mkdir "$work/token"
  admin token create -ttl=10m -no-default-policy -policy=cred-broker -format=json | jq -er '.auth.client_token' >"$work/token/token"
  flags+=(-v "$work/token:/bao:ro" -e BAO_TOKEN_FILE=/bao/token -e BAO_KV_URL=http://127.0.0.1:8200/v1/secret
    -e 'DATABASE_URL=postgres://cred_broker_runtime@127.0.0.1/postgres?sslmode=disable')
fi
curl -fs --max-time 2 --retry 12 --retry-all-errors --retry-delay 1 --noproxy '*' --cacert "$work/ca.crt" \
  https://127.0.0.2:5556/dex/.well-known/openid-configuration >/dev/null
broker=$(docker run -d "${flags[@]}" -v "$work/lab:/lab:ro" \
  -e OIDC_CLIENT_ID=broker -e OIDC_CLIENT_SECRET=oidc-test-client -e OIDC_ISSUER=https://127.0.0.2:5556/dex \
  -e OIDC_REDIRECT_URL=https://127.0.0.1:8443/callback -e SSL_CERT_FILE=/lab/ca.crt -e TLS_CERT=/lab/server.crt \
  -e TLS_KEY=/lab/server.key -e GATEWAY_CA=/lab/ca.crt -e TOOL_CATALOG_FILE=/lab/tools.json "$image")
containers+=("$broker")
curl -fs --retry 12 --retry-all-errors --retry-delay 1 --noproxy '*' --cacert "$work/ca.crt" https://127.0.0.1:8443/readyz || { docker logs "$broker" --tail 5; exit 1; }
uv run --no-project --with playwright==1.63.0 --python 3.11 python integration/ui_browser.py "$mode" "${pg:-$broker}"
if [[ $mode == standalone ]]; then
  [[ -s "$work/data/metadata/broker.db" && -s "$work/data/secrets/manifest" ]]
  if grep -aFrq 'fixture-ui-' "$work/data"; then
    echo 'Unencrypted test credential in local data' >&2
    exit 1
  fi
fi
docker logs "$broker" >"$work/log" 2>&1
if grep -qE 'fixture-ui-|oidc-test-|code=|id_token|access_token' "$work/log"; then
  echo "Sensitive data in Broker logs" >&2
  exit 1
fi
echo "Browser and broker logs passed ($mode)"
