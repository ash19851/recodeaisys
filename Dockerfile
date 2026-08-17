# syntax=docker/dockerfile:1

# ---- build stage ----
FROM golang:1.26-alpine AS build
WORKDIR /src

# Cache dependencies first.
COPY go.mod go.sum ./
RUN go mod download

# Source layout: cmd/, internal/, web/ (go:embed UI).
COPY cmd ./cmd
COPY internal ./internal
COPY web ./web

RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/recall ./cmd/recall

# ---- run stage ----
# Static binary, no CGO. alpine (docker.io) instead of gcr.io/distroless:
# gcr.io is frequently unreachable from CN networks and NAS registry mirrors
# only cover docker.io.
FROM alpine:3
COPY --from=build /out/recall /usr/local/bin/recall
# Run as an unprivileged user; the /data volume must be writable by uid 1000
# (see README "volume ownership" note; chown -R 1000:1000 on first use).
RUN addgroup -g 1000 recall && adduser -D -u 1000 -G recall recall
USER recall
EXPOSE 8080
VOLUME /data
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/recall", "serve", "--addr", ":8080", "--db", "/data/recall.db"]
