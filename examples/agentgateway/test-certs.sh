#!/usr/bin/env bash
# A one-day test identity for the example Service and gateway only.
set -euo pipefail
umask 077
dir=$(mktemp -d "${TMPDIR:-/tmp}/cred-broker-certs.XXXXXXXX")
cd "$dir"
trap 'rm -f ca.key ca.srl server.csr client.csr server.ext client.ext' EXIT
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj /CN=cred-broker-example-ca -addext 'basicConstraints=critical,CA:TRUE' \
  -keyout ca.key -out ca.crt
printf 'extendedKeyUsage=serverAuth\nsubjectAltName=DNS:cred-broker\n' > server.ext
printf 'extendedKeyUsage=clientAuth\nsubjectAltName=URI:spiffe://example.org/ns/gateways/sa/gateway\n' > client.ext
for role in server client; do
  openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
    -subj "/CN=$role" -keyout "$role.key" -out "$role.csr"
  openssl x509 -req -in "$role.csr" -CA ca.crt -CAkey ca.key -CAcreateserial \
    -days 1 -extfile "$role.ext" -out "$role.crt"
done
pwd
