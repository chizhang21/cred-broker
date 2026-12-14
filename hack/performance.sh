#!/usr/bin/env bash
# Both probes use fresh anonymous disk volumes. Never use the caller's database.
set -euo pipefail
mode=${1:-sqlite}
seconds=${PERF_SECONDS:-30}
if [[ $# -gt 1 || ( "$mode" != sqlite && "$mode" != postgres && "$mode" != both ) || ! $seconds =~ ^[1-9][0-9]?$ ]]; then
  echo 'Usage: PERF_SECONDS=30 bash hack/performance.sh [sqlite|postgres|both] (1-99 seconds per stage)' >&2
  exit 2
fi
work=$(mktemp -d)
pg=
cleanup() {
  local rc=$?
  if [[ -n $pg ]]; then docker stop -t 5 "$pg" >/dev/null || rc=1; fi
  rm -rf "$work"
  return "$rc"
}
trap cleanup EXIT
CGO_ENABLED=0 go test -c -tags performance -o "$work/probe" ./internal/broker
chmod 755 "$work/probe"
image=postgres:17.6-alpine
probe() {
  docker run --rm --read-only --network="$2" --user postgres --cap-drop ALL --security-opt=no-new-privileges \
    -v "$work/probe:/probe:ro" -v /var/lib/postgresql/data -e TMPDIR=/var/lib/postgresql/data \
    -e PERF_BACKEND="$1" -e PERF_SECONDS="$seconds" --entrypoint /probe "$image" \
    -test.v -test.run='^TestAuthorizationLoad$' -test.timeout=10m
}
rc=0
if [[ $mode != postgres ]]; then probe sqlite none || rc=1; fi
if [[ $mode != sqlite ]]; then
  pg=$(docker run --rm -d --network=none -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=load_lab \
    "$image" -c listen_addresses=127.0.0.1)
  for _ in {1..45}; do
    if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres -d load_lab >/dev/null; then break; fi
    sleep 1
  done
  probe postgres "container:$pg" || rc=1
fi
exit "$rc"
