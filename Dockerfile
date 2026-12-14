FROM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY deploy/runtime.go deploy/postgres-runtime.sql ./deploy/
RUN CGO_ENABLED=0 go build -trimpath -o /cred-broker ./cmd/cred-broker

FROM scratch
COPY LICENSE THIRD_PARTY_NOTICES.txt /usr/share/doc/cred-broker/
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /cred-broker /cred-broker
USER 65532:65532
EXPOSE 8443 9443
ENTRYPOINT ["/cred-broker"]
