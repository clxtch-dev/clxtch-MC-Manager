# Copyright (c) 2026 clxtch.dev
FROM node:24-trixie-slim AS dashboard
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/index.html web/tsconfig.json ./
COPY web/src/ src/
RUN npm run build

FROM golang:1.26-trixie AS backend
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/clxtch-api ./cmd/clxtch-api

FROM debian:trixie-slim
LABEL org.opencontainers.image.title="clxtch MC-Manager" \
      org.opencontainers.image.version="0.0.1" \
      org.opencontainers.image.vendor="clxtch.dev" \
      org.opencontainers.image.source="https://github.com/clxtch-dev/clxtch-MC-Manager"
RUN apt-get update && apt-get install --no-install-recommends -y ca-certificates && rm -rf /var/lib/apt/lists/* \
    && install -d -o 10001 -g 10001 -m 0700 /var/lib/clxtch/uploads
COPY --from=dashboard /src/web/dist/ /opt/clxtch/web/
COPY --from=backend /out/clxtch-api /usr/local/bin/clxtch-api
USER 10001:10001
ENV CLXTCH_WEB_DIR=/opt/clxtch/web CLXTCH_LISTEN=0.0.0.0:8443
EXPOSE 8443
ENTRYPOINT ["/usr/local/bin/clxtch-api"]
