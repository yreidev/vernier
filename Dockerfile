# Stage 1: Build embedded React console (HeroUI v3)
FROM --platform=$BUILDPLATFORM node:24-alpine AS web

ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
WORKDIR /src/web

RUN corepack enable && corepack prepare pnpm@10 --activate

COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile

COPY web/ ./
RUN pnpm run build

# Stage 2: Build static Go single binary with embedded frontend & CHANGELOG
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN mkdir -p internal/webembed/dist && rm -rf internal/webembed/dist/*
COPY --from=web /src/web/dist/ internal/webembed/dist/

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=0.1.0
ARG REPO_SLUG="yreidev/vernier"

RUN CGO_ENABLED=0 GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-amd64}" \
    go build -trimpath -buildvcs=false \
    -ldflags "-s -w -X main.version=${VERSION} -X main.repoSlug=${REPO_SLUG}" \
    -o /out/vernier ./cmd/vernier

# Stage 3: Minimal non-root runtime image
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata wget \
    && addgroup -g 10001 -S app \
    && adduser -u 10001 -S -G app -h /app app \
    && mkdir -p /app/data \
    && chown -R app:app /app

WORKDIR /app
COPY --from=build /out/vernier /app/vernier

USER app

EXPOSE 8080

ENV ADDR=:8080 \
    DATA_DIR=/app/data

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/app/vernier"]
