FROM golang:1.26-alpine AS build
WORKDIR /src
RUN apk add --no-cache ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/oc-zen-bypasser ./cmd/oc-zen-bypasser

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/oc-zen-bypasser /oc-zen-bypasser
COPY config.example.yaml /config.yaml
EXPOSE 8080 8081
VOLUME ["/data"]
# 容器内默认监听全网卡（env 覆盖会优先于配置文件中的同名字段）
ENV OCZEN_LISTEN=0.0.0.0:8080 \
    OCZEN_ADMIN_LISTEN=0.0.0.0:8081 \
    OCZEN_DB=/data/oczen.db
ENTRYPOINT ["/oc-zen-bypasser", "-config", "/config.yaml"]
