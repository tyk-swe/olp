# syntax=docker/dockerfile:1
FROM golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS go-build
ARG TARGETARCH
ARG OLP_VERSION
# The release workflow builds with the release tag, so the binary trusts only
# release signing keys for the documents it embeds.
ARG OLP_GO_TAGS=
ARG BUILDKIT_SBOM_SCAN_STAGE=true
WORKDIR /src
ENV CGO_ENABLED=1 GOTOOLCHAIN=local
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN test "$(go env GOARCH)" = "$TARGETARCH"
COPY go.mod go.sum package.json ./
RUN go mod download
COPY cmd ./cmd
COPY guardrails ./guardrails
COPY inference ./inference
COPY internal ./internal
COPY management ./management
COPY plugin ./plugin
RUN version=$(sed -n 's/  "version": "\([^" ]*\)",/\1/p' package.json) && \
    test -n "$version" && test "${OLP_VERSION:-$version}" = "$version" && \
    mkdir -p /out && go build -mod=readonly -trimpath -tags="$OLP_GO_TAGS" \
      -ldflags="-s -w -X main.Version=$version" -o /out/olp ./cmd/olp
RUN go version -m /out/olp > /out/go-build-info.txt && ldd /out/olp > /out/native-link.txt
RUN cp internal/domain/operations/tokenization/estimate/ranks/LICENSE /out/TIKTOKEN-LICENSE
RUN install -d -m 0700 /rootfs/run/olp/secrets && install -d -m 0755 /rootfs/run/olp/database

FROM node:26.15.0-alpine@sha256:86e5f875d14818ce8131f24a3e8936c20694140045b8f03b645e60534852424e AS node

FROM ghcr.io/pnpm/pnpm:12.29.0-alpine@sha256:8d85b4dffb4b325c009f4819ab10ac24b240d8bef894e54acc07351ecf926a85 AS console-build
ARG BUILDKIT_SBOM_SCAN_STAGE=true
ENV CI=true
WORKDIR /src
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/lib/libatomic.so.1 /usr/lib/
COPY package.json pnpm-workspace.yaml pnpm-lock.yaml ./
COPY console/package.json ./console/package.json
RUN pnpm install --frozen-lockfile --store-dir /pnpm/store
COPY console ./console
COPY management/management.json ./management/management.json
RUN pnpm --dir console api:generate && pnpm --dir console build

FROM gcr.io/distroless/cc-debian13:nonroot@sha256:147226966a55b5d45e282d5c504872f2b0abcc2ef2a3a7eba44f8e175f872bdd
ARG OLP_VERSION=0.2.0
LABEL org.opencontainers.image.source="https://github.com/tyk-swe/olp" \
      org.opencontainers.image.title="OpenLLMProxy" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.version="$OLP_VERSION"
COPY --from=go-build /out/olp /usr/local/bin/olp
COPY --from=go-build /out/*LICENSE* /out/*txt /usr/share/doc/openllmproxy/
COPY --from=console-build /src/console/build /opt/olp/console
COPY LICENSE NOTICE /usr/share/doc/openllmproxy/
COPY --from=go-build --chown=65532:65532 /rootfs/run/olp /run/olp
ENV OLP_CONSOLE_DIR=/opt/olp/console OLP_LISTEN_ADDR=0.0.0.0:8080 OLP_OBSERVABILITY_LISTEN_ADDR=0.0.0.0:9090
EXPOSE 8080 9090
USER 65532:65532
STOPSIGNAL SIGTERM
ENTRYPOINT ["/usr/local/bin/olp"]
CMD ["all"]
