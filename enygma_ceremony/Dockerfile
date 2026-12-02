# Build with a directory containing the verified Linux release asset (see RUNBOOK.md).
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
ARG TARGETARCH
COPY --chmod=0555 rayls-ceremony-linux-${TARGETARCH} /usr/local/bin/rayls-ceremony

USER 65532:65532
WORKDIR /srv/ceremony
EXPOSE 80/tcp 443/tcp
STOPSIGNAL SIGINT
ENTRYPOINT ["/usr/local/bin/rayls-ceremony", "coordinate"]
