# Prebuilt-image Dockerfile for fnOS deployment.
# Uses the statically-linked `recall` binary built on a dev machine (see README.md),
# so the NAS only needs to pull the small alpine base image — no Go build on the NAS.
FROM alpine:3
# chmod 0755 (not chmod +x) is required: files uploaded via the fnOS web
# file manager can lose read/exec bits, and COPY preserves the source mode.
# Read permission matters: /dl/recall streams the binary from disk, and an
# execute-only file (e.g. 0111) starts fine but downloads fail with 500.
COPY recall /usr/local/bin/recall
RUN chmod 0755 /usr/local/bin/recall
# Run as an unprivileged user; the ./data directory must be writable by
# uid 1000 (see README.md volume ownership note).
RUN addgroup -g 1000 recall && adduser -D -u 1000 -G recall recall
USER recall
EXPOSE 8080
VOLUME /data
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/recall", "serve", "--addr", ":8080", "--db", "/data/recall.db"]
