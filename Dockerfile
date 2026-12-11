# modelbox dashboard image (web UI + APIs + node control plane).
#
#   docker build -t ghcr.io/finn-freitag/modelbox-dashboard --build-arg VERSION=v1.0.0 .
#   docker buildx build --platform linux/amd64,linux/arm64 .
#
# Stage 1 builds the React UI (web/), stage 2 embeds it (internal/dashboard/ui/dist)
# into a static Go binary, stage 3 is distroless and runs as uid/gid 10001.

FROM --platform=$BUILDPLATFORM node:25-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
COPY templates/ /src/templates/
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/ internal/
COPY templates/ templates/
COPY cmd/modelbox-dashboard/ cmd/modelbox-dashboard/
COPY --from=web /src/web/dist/ internal/dashboard/ui/dist/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOFLAGS=-p=2 \
    go build -trimpath -ldflags="-s -w -X github.com/finn-freitag/modelbox/internal/dashboard/version.Version=${VERSION}" \
    -o /out/modelbox-dashboard ./cmd/modelbox-dashboard
# /data (CA, bootstrap token file) and /data/tmp (multipart upload spill files);
# named volumes are initialised from it, ownership carries over.
RUN mkdir -p /out/data/tmp /out/bootstrap

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/modelbox-dashboard /modelbox-dashboard
COPY --from=build --chown=10001:10001 /out/data /data
COPY --from=build --chown=10001:10001 /out/bootstrap /bootstrap
USER 10001:10001
ENV MODELBOX_DATA_DIR=/data TMPDIR=/data/tmp
VOLUME ["/data"]
EXPOSE 8080 7443
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --start-interval=2s --retries=3 CMD ["/modelbox-dashboard", "healthcheck"]
ENTRYPOINT ["/modelbox-dashboard"]
