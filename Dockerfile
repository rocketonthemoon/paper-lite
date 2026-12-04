# Stage 1: compile the editor UI (ui/ -> public/). Only the built assets are copied into the runtime image.
FROM node:22-slim AS ui
WORKDIR /build
COPY package.json package-lock.json ./
RUN npm ci --ignore-scripts
COPY shared ./shared
COPY ui ./ui
RUN npm run build

# Stage 2: compile the static Go server binary cleanly with CGO disabled.
FROM golang:1.26-bookworm AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/weft ./cmd/weft
RUN printf '%s\n' \
  'package main' \
  'import ("encoding/json"; "os")' \
  'func main() {' \
  '  var d struct { Channels struct { Stable struct { Downloads map[string][]struct{ Platform, URL string } `json:"downloads"` } `json:"Stable"` } `json:"channels"` }' \
  '  if err := json.NewDecoder(os.Stdin).Decode(&d); err != nil { os.Exit(1) }' \
  '  for _, x := range d.Channels.Stable.Downloads["chrome-headless-shell"] {' \
  '    if x.Platform == os.Args[1] { os.Stdout.WriteString(x.URL); return }' \
  '  }' \
  '  os.Exit(1)' \
  '}' > /tmp/chs.go && CGO_ENABLED=0 go build -trimpath -o /out/chs-url /tmp/chs.go

# Stage 3: minimal Debian runtime with headless Chromium and zero Node.js/npm.
FROM debian:bookworm-slim
WORKDIR /app

# Headless Chromium (chrome-headless-shell) powers MCP get_screenshot / get_computed_styles
# without pulling full desktop Chromium, GTK, GStreamer, or LLVM/Mesa bloat.
# SECURITY_REFRESH: CI passes the run id so cached layers do not skip new Debian security updates.
ARG SECURITY_REFRESH=""
RUN --mount=type=bind,from=go-builder,source=/out/chs-url,target=/usr/local/sbin/chs-url \
    echo "security refresh: ${SECURITY_REFRESH:-none}" \
    && apt-get update && apt-get upgrade -y --no-install-recommends \
    && apt-get install -y --no-install-recommends \
      ca-certificates curl unzip \
      libnss3 libnspr4 libatk1.0-0 libatk-bridge2.0-0 libcups2 libdrm2 \
      libxkbcommon0 libxcomposite1 libxdamage1 libxfixes3 libxrandr2 libgbm1 \
      libpango-1.0-0 libcairo2 libasound2 fonts-liberation fonts-dejavu-core \
    && arch="$(uname -m)" \
    && case "$arch" in \
         x86_64|amd64) plat="linux64" ;; \
         aarch64|arm64) plat="linux-arm64" ;; \
         *) echo "Unsupported arch: $arch" >&2; exit 1 ;; \
       esac \
    && url="$(curl -fsSL https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json \
         | /usr/local/sbin/chs-url "$plat")" \
    && curl -fsSL "$url" -o /tmp/chs.zip \
    && unzip -q /tmp/chs.zip -d /opt \
    && mv "/opt/chrome-headless-shell-$plat" /opt/chrome-headless-shell \
    && ln -s /opt/chrome-headless-shell/chrome-headless-shell /usr/local/bin/chrome-headless-shell \
    && rm -rf /tmp/chs.zip /var/lib/apt/lists/* \
    && apt-get purge -y --auto-remove curl unzip \
    && groupadd -r weft && useradd -r -g weft -u 10001 -m -d /home/weft weft \
    && mkdir -p /app/data && chown -R weft:weft /app/data

ENV HOST=0.0.0.0 PORT=3000 DATA_DIR=/app/data \
    CHROME_PATH=/usr/local/bin/chrome-headless-shell \
    CHROME_FLAGS="--no-sandbox --disable-dev-shm-usage --disable-gpu"

COPY --from=go-builder /out/weft /usr/local/bin/weft
COPY --from=ui /build/public ./public
USER weft
EXPOSE 3000
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
  CMD ["/usr/local/bin/weft", "--healthcheck"]
CMD ["/usr/local/bin/weft"]
