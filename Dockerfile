# syntax=docker/dockerfile:1

# Builds the fetch-engine image: one static binary on distroless, linux/amd64 only.
# See deploy/README.md for the build command and the Compose deployment.

FROM golang:1.27.1@sha256:162be5298a40ed317005c8339c6de4d10d3eef336d66dc8e9259b03ab9d3a6d2 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY . .
ARG VERSION=dev
ARG REVISION=unknown
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION -X main.revision=$REVISION" \
    -o /out/fetch-engine ./cmd/server

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/fetch-engine /fetch-engine
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/Elven9/fetch-engine" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$REVISION"
ENV FETCH_ENGINE_LISTEN=:8080 \
    FETCH_ENGINE_OPS_LISTEN=:9464 \
    FETCH_ENGINE_BLOB_ROOT=/var/lib/fetch-engine/blobs
EXPOSE 8080 9464
USER 65532:65532
ENTRYPOINT ["/fetch-engine"]
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 CMD ["/fetch-engine", "healthcheck"]
