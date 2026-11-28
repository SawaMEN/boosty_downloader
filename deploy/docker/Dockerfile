# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS=linux
ARG TARGETARCH=amd64
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/boosty-downloader ./cmd/boosty-downloader

FROM alpine:3.22
RUN apk add --no-cache ca-certificates zstd ffmpeg libva mesa-va-gallium && mkdir -p /etc/boosty-downloader /var/lib/boosty-downloader
COPY --from=builder /out/boosty-downloader /usr/local/bin/boosty-downloader
EXPOSE 8443
ENTRYPOINT ["/usr/local/bin/boosty-downloader"]
