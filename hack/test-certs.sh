#!/usr/bin/env bash
set -euo pipefail
umask 077
cd "${1:?temporary output directory}"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=cred-broker-test -keyout ca.key -out ca.crt 2>/dev/null
for role in server client; do
  openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=$role" -keyout "$role.key" -out "$role.csr" 2>/dev/null
  if [ "$role" = client ]; then
    printf 'extendedKeyUsage=clientAuth\nsubjectAltName=URI:spiffe://lab/gateway\n' > client.ext
  else
    printf 'extendedKeyUsage=serverAuth\nsubjectAltName=DNS:broker,DNS:upstream,DNS:cred-broker,DNS:cred-broker-management,IP:127.0.0.1,IP:127.0.0.2,DNS:broker.%s.svc.cluster.local,DNS:upstream.%s.svc.cluster.local\n' "${2:-lab}" "${2:-lab}" > server.ext
  fi
  openssl x509 -req -in "$role.csr" -CA ca.crt -CAkey ca.key -CAcreateserial -days 1 -extfile "$role.ext" -out "$role.crt"
done
