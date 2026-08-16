# Prebuilt-image Dockerfile for fnOS deployment.
# Uses the statically-linked `recall` binary built on a dev machine (see README.md),
# so the NAS only needs to pull the small alpine base image — no Go build on the NAS.
FROM alpine:3
# chmod +x is required: files uploaded via the fnOS web file manager lose
# their executable bit, and COPY preserves the source mode.
COPY recall /usr/local/bin/recall
RUN chmod +x /usr/local/bin/recall
EXPOSE 8080
VOLUME /data
ENTRYPOINT ["/usr/local/bin/recall", "serve", "--addr", ":8080", "--db", "/data/recall.db"]
