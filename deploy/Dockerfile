# syntax=docker/dockerfile:1
FROM golang:1.27.5-trixie@sha256:7431b4b97b9492df0caa432bb1ea7f2c82c7018d2f7a19ae682695d521b74ac2 AS go-build
ARG TARGETARCH
ARG BUILDKIT_SBOM_SCAN_STAGE=true
WORKDIR /src
ENV CGO_ENABLED=1 GOTOOLCHAIN=local
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN test "$(go env GOARCH)" = "$TARGETARCH" && \
    install -d -m 0700 /rootfs/run/olp/secrets && install -d -m 0755 /rootfs/run/olp/database
COPY go.mod go.sum ./
RUN go mod download
COPY --parents --exclude=**/*_test.go --exclude=**/testdata \
    cmd/olp internal management/*.go management/management.json plugin/abi package.json ./
ARG OLP_VERSION
# The release workflow builds with the release tag, so the binary trusts only
# release signing keys for the documents it embeds.
ARG OLP_GO_TAGS=
RUN --mount=type=cache,target=/root/.cache/go-build <<'EOF'
version=$(sed -n 's/  "version": "\([^" ]*\)",/\1/p' package.json)
test -n "$version"
test "${OLP_VERSION:-$version}" = "$version"
go build -mod=readonly -trimpath -tags="$OLP_GO_TAGS" \
    -ldflags="-s -w -X main.Version=$version" -o /out/olp ./cmd/olp
go version -m /out/olp > /out/go-build-info.txt
ldd /out/olp > /out/native-link.txt
cp internal/domain/operations/tokenization/estimate/ranks/LICENSE /out/TIKTOKEN-LICENSE
EOF

FROM node:26.15.1-alpine@sha256:5f34ae846dc28d3666d2929d94301a3cf79ca946c36f467525ee869dfb171e33 AS node

FROM ghcr.io/pnpm/pnpm:12.31.0-alpine@sha256:36782692a866672fa06ee52f72512d2799ff35691f75e6b38449531f4b62514f AS console-build
ARG BUILDKIT_SBOM_SCAN_STAGE=true
ENV CI=true
WORKDIR /src
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/lib/libatomic.so.1 /usr/lib/
COPY --parents package.json pnpm-workspace.yaml pnpm-lock.yaml console/package.json ./
RUN --mount=type=cache,target=/pnpm/store pnpm install --frozen-lockfile --store-dir /pnpm/store
COPY --parents --exclude=**/*.test.ts console/scripts console/src console/static \
    console/tsconfig.json console/vite.config.ts management/management.json ./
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
