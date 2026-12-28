# syntax=docker/dockerfile:1

FROM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN corepack enable && pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM golang:1.26-bookworm AS server
ARG ONNXRUNTIME_VERSION=1.31.0
ARG VERSION=dev
ARG TARGETARCH
WORKDIR /src
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends clang curl; \
    arch="${TARGETARCH:-$(dpkg --print-architecture)}"; \
    case "$arch" in \
      amd64) ort_arch=x64 ;; \
      arm64) ort_arch=aarch64 ;; \
      *) echo "unsupported architecture: $arch" >&2; exit 1 ;; \
    esac; \
    curl -fL --retry 4 -o ort.tgz \
      "https://github.com/microsoft/onnxruntime/releases/download/v${ONNXRUNTIME_VERSION}/onnxruntime-linux-${ort_arch}-${ONNXRUNTIME_VERSION}.tgz"; \
    tar -xzf ort.tgz; \
    rm ort.tgz; \
    mv "onnxruntime-linux-${ort_arch}-${ONNXRUNTIME_VERSION}" /src/onnxruntime; \
    rm -rf /var/lib/apt/lists/*
ENV CGO_ENABLED=1 CC=clang
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY scripts/ scripts/
COPY --from=web /src/web/dist internal/httpui/dist
# bake the models so the image works out of the box
RUN ./scripts/download-models.sh models
RUN go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/server ./cmd/server

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates ffmpeg \
    && rm -rf /var/lib/apt/lists/*
COPY --from=server /out/server /app/server
COPY --from=server /src/onnxruntime/lib/ /app/onnxruntime-lib/
COPY --from=server /src/models/ /app/models/
ENV FACE_RECOGNITION_ADDR=:8080 \
    FACE_RECOGNITION_DB=/app/data/faces.sqlite3 \
    FACE_RECOGNITION_MODELS=/app/models \
    FACE_RECOGNITION_ORT_LIB=/app/onnxruntime-lib/libonnxruntime.so
EXPOSE 8080
VOLUME ["/app/data"]
ENTRYPOINT ["/app/server"]
