# syntax=docker/dockerfile:1

# --- build stage: static, CGO-free binary -----------------------------------
# Pinned by digest for reproducible/supply-chain-safe builds.
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src

# Cache module downloads separately from the source.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# Version is derived from the first CHANGELOG heading, like the Makefile.
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=$(sed -n 's/^## \[\([^]]*\)\].*/\1/p' CHANGELOG.md | head -1)" \
    -o /eyoradar .

# --- runtime stage ----------------------------------------------------------
# Pinned by digest too: bump it to pick up a new Alpine point release.
FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

# ca-certificates: TLS checks (https/smtp/imap/pop) and shoutrrr alerts.
# su-exec: drop privileges after fixing the data-dir ownership.
# wget: container HEALTHCHECK. tzdata: correct timestamps.
RUN apk add --no-cache ca-certificates su-exec wget tzdata \
    && addgroup -S eyoradar \
    && adduser -S -G eyoradar -H -h /data eyoradar

COPY --from=build /eyoradar /usr/local/bin/eyoradar
COPY LICENSE NOTICE /usr/share/licenses/eyoradar/
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh

# /data holds the SQLite file (bind-mounted from the host in compose).
WORKDIR /data
EXPOSE 8080

# Public /healthz needs no auth. Adjust the port if you change `listen:`.
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s \
    CMD wget -q -O- http://127.0.0.1:8080/healthz >/dev/null 2>&1 || exit 1

ENTRYPOINT ["docker-entrypoint.sh"]
CMD ["-config", "/etc/eyoradar/eyoradar.yaml"]
