# syntax=docker/dockerfile:1
#
# 两阶段构建。构建在 GitHub Actions 上进行，服务器只拉取镜像，
# 所以这里不假设任何特定地区的网络环境。
FROM golang:1.25-alpine AS build
WORKDIR /src

# 可选的构建期代理（默认不启用）。CI 不需要，某些本地网络需要。
ARG HTTP_PROXY
ARG HTTPS_PROXY
ENV HTTP_PROXY=$HTTP_PROXY
ENV HTTPS_PROXY=$HTTPS_PROXY

ARG APK_MIRROR=
# 仅当显式传入 APK_MIRROR 时才替换 Alpine 源；默认走官方源。
RUN if [ -n "$APK_MIRROR" ]; then \
      sed -i "s|dl-cdn.alpinelinux.org|${APK_MIRROR}|g" /etc/apk/repositories; \
    fi \
 && apk add --no-cache git ca-certificates

# 仅当显式传入 GOPROXY_ARG 时才覆盖代理；默认走官方 proxy.golang.org。
ARG GOPROXY_ARG=
RUN if [ -n "$GOPROXY_ARG" ]; then go env -w GOPROXY="${GOPROXY_ARG}"; fi

COPY go.mod go.sum ./
RUN go mod download

COPY . .
# CGO 关闭：SQLite 用纯 Go 的 modernc 实现，镜像可移植到任意架构。
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/readest-sync .

FROM alpine:3.22
WORKDIR /app

# ca-certificates：出站 HTTPS（OAuth provider、DeepL、Open Library、Edge TTS）
# tzdata：日志与 ISO 时间戳使用的本地时区
RUN apk add --no-cache ca-certificates tzdata \
 && adduser -D -u 10001 -h /app appuser \
 && mkdir -p /app/data \
 && chown -R appuser:appuser /app

COPY --from=build /out/readest-sync /app/readest-sync

# 运行时数据：sqlite 文件 + 上传的书籍
VOLUME ["/app/data"]
ENV LISTEN_ADDR=:8080 \
    METADATA_DSN=file:/app/data/readest.db \
    LOCAL_ROOT=/app/data/files
EXPOSE 8080

# 以非 root 运行
USER appuser

ENTRYPOINT ["/app/readest-sync"]
