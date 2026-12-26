# syntax=docker/dockerfile:1.7
# LowMail webmail: the web interface and the Go server in one small image.
#
# Every program below runs on the build machine's own processor: Go compiles
# for the target and the last stage only copies files, so an arm64 image is
# built without emulation.

ARG GO_VERSION=1.27
ARG BUN_VERSION=1.4
ARG ALPINE_VERSION=3.25

# ---- web interface ---------------------------------------------------------
FROM --platform=$BUILDPLATFORM oven/bun:${BUN_VERSION} AS web
WORKDIR /src
COPY package.json bun.lock ./
RUN bun install --frozen-lockfile
COPY index.html vite.config.ts svelte.config.js tsconfig.json ./
COPY public public
COPY src src
RUN bun run build

# ---- server ----------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY . .
COPY --from=web /src/internal/webui/dist internal/webui/dist
COPY --from=web /src/node_modules node_modules
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    mkdir -p /out/notices \
    && cp LICENSE THIRD_PARTY_NOTICES.md /out/notices/ \
    && go run ./tools/licenses > /out/notices/THIRD_PARTY_LICENSES.txt
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w" -o /out/lowmail ./cmd/lowmail

# ---- user and data folder --------------------------------------------------
FROM --platform=$BUILDPLATFORM alpine:${ALPINE_VERSION} AS files
RUN addgroup -S -g 10001 lowmail \
    && adduser -S -D -H -u 10001 -G lowmail -h /data -s /sbin/nologin lowmail \
    && mkdir /data

# ---- runtime ---------------------------------------------------------------
# Alpine brings the CA certificates and a shell for maintenance.
FROM alpine:${ALPINE_VERSION}
COPY --from=files /etc/passwd /etc/group /etc/
# The same user id as the images up to 0.3.0: existing volumes belong to it.
COPY --from=files --chown=10001:10001 /data /data
COPY --from=build /out/lowmail /usr/local/bin/lowmail
COPY --from=build /out/notices /usr/share/licenses/lowmail
USER lowmail
ENV LOWMAIL_DATA_DIR=/data \
    LOWMAIL_LISTEN=0.0.0.0:8480
VOLUME ["/data"]
EXPOSE 8480
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["lowmail", "healthcheck"]
ENTRYPOINT ["lowmail"]
CMD ["serve"]
