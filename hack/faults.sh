#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/seed"
uid=$(id -u)
if (( uid == 0 )); then
  uid=65532
  chown "$uid" "$work/seed"
fi

image=$(awk '/^FROM golang:/ {print $2; exit}' Dockerfile)
CGO_ENABLED=0 GOOS=linux go test -mod=readonly -c -o "$work/probe" ./internal/broker
chmod 0755 "$work/probe"
docker run --rm --network none --read-only --user "$uid:$(id -g)" \
  --cap-drop ALL --security-opt no-new-privileges --pids-limit 64 --memory 192m \
  --tmpfs /tmp:rw,nosuid,nodev,noexec,size=16m,mode=1777 \
  --tmpfs /fault:rw,nosuid,nodev,noexec,size=1m,mode=1777 \
  --mount "type=bind,src=$work/probe,dst=/probe,readonly" \
  --mount "type=bind,src=$work/seed,dst=/seed" \
  --mount "type=bind,src=$work/seed,dst=/readonly,readonly" \
  --env CRED_BROKER_TEST_MOUNTS=1 --entrypoint /probe "$image" \
  -test.timeout=1m -test.v -test.run '^TestStorage(Interrupt|DeleteRetry|Full|ReadOnly)$'
