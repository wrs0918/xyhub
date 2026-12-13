# Stage 1: Build React 19 + shadcn/ui SPA (native on build host)
FROM --platform=$BUILDPLATFORM node:22-alpine AS web-builder
WORKDIR /build
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# Stage 2: Native Go cross-compilation with embedded SPA (no QEMU emulation)
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS go-builder
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY embed.go ./
COPY --from=web-builder /build/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} go build -trimpath -ldflags="-s -w" -o /out/xyhub ./cmd/xyhub

# Stage 3: Single-container Alpine runtime with optional headless Chromium (set --build-arg INSTALL_CHROMIUM=0 for slim)
FROM alpine:3.21
ARG INSTALL_CHROMIUM=1
RUN apk add --no-cache ca-certificates tzdata ffmpeg \
    && if [ "${INSTALL_CHROMIUM}" = "1" ]; then \
         apk add --no-cache chromium nss freetype harfbuzz fontconfig font-wqy-zenhei \
         && fc-cache -f; \
       fi \
    && adduser -D -u 1000 appuser \
    && mkdir -p /data/uploads /data/browser_profile \
    && chown -R appuser:appuser /data

COPY --from=go-builder /out/xyhub /usr/local/bin/xyhub

LABEL org.opencontainers.image.source="https://github.com/wrs0918/xyhub" \
      org.opencontainers.image.description="Lightweight Go + React multi-channel digital goods fulfillment hub" \
      org.opencontainers.image.licenses="GPL-3.0"

ENV DATA_DIR=/data \
    HOST=0.0.0.0 \
    PORT=8080 \
    TZ=Asia/Shanghai \
    BROWSER_BIN=/usr/bin/chromium-browser

USER appuser
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --retries=3 CMD ["/usr/local/bin/xyhub", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/xyhub", "serve"]
