# Build stage
FROM golang:1.22.2-alpine AS builder
WORKDIR /app
COPY . .
RUN go mod download
RUN go build -o sublinkX

# Final stage
FROM alpine:latest
ARG TARGETARCH
WORKDIR /app

# 设置时区为 Asia/Shanghai（二进制已内嵌 tzdata，无需在镜像中安装时区包）
ENV TZ=Asia/Shanghai

# 安装 ca-certificates 与内置 mihomo 测速内核
# 可选覆盖版本：docker build --build-arg MIHOMO_VERSION=v1.19.36
ARG MIHOMO_VERSION=""
RUN apk add --no-cache ca-certificates curl gzip && \
    ARCH="${TARGETARCH:-amd64}" && \
    case "$ARCH" in \
      amd64) M_ARCH="linux-amd64-v1" ;; \
      arm64) M_ARCH="linux-arm64" ;; \
      *) M_ARCH="linux-amd64-v1" ;; \
    esac && \
    TAG="${MIHOMO_VERSION}"; \
    if [ -z "$TAG" ]; then \
      TAG=$(curl -fsSLI --retry 3 -o /dev/null -w '%{url_effective}' https://github.com/MetaCubeX/mihomo/releases/latest | sed 's#.*/##'); \
    fi; \
    if [ -z "$TAG" ]; then echo "无法获取 mihomo 最新版本"; exit 1; fi; \
    echo "Installing mihomo ${TAG} (${M_ARCH})"; \
    curl -fsSL --retry 3 "https://github.com/MetaCubeX/mihomo/releases/download/${TAG}/mihomo-${M_ARCH}-${TAG}.gz" -o /tmp/mihomo.gz && \
    gzip -d /tmp/mihomo.gz && mv /tmp/mihomo /usr/local/bin/mihomo && chmod +x /usr/local/bin/mihomo && \
    apk del curl gzip

# 部分环境需要手动创建目录
RUN mkdir -p /app/db /app/logs /app/template && chmod 777 /app/db /app/logs /app/template

COPY --from=builder /app/sublinkX /app/sublinkX
EXPOSE 8000
CMD ["/app/sublinkX"]

