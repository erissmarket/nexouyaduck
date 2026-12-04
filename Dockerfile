FROM --platform=$BUILDPLATFORM golang:1.26 AS builder

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG SINGBOX_VERSION=1.14.4

ENV CGO_ENABLED=0
WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /app/nexouyaduck .

# Pre-download sing-box binary for the target architecture so the container starts with sing-box ready
RUN mkdir -p /app/bin && \
    wget -qO /tmp/sb.tar.gz "https://github.com/SagerNet/sing-box/releases/download/v${SINGBOX_VERSION}/sing-box-${SINGBOX_VERSION}-${TARGETOS}-${TARGETARCH}.tar.gz" && \
    tar -xzf /tmp/sb.tar.gz -C /app/bin --strip-components=1 "sing-box-${SINGBOX_VERSION}-${TARGETOS}-${TARGETARCH}/sing-box" && \
    chmod +x /app/bin/sing-box && rm -f /tmp/sb.tar.gz || true

FROM alpine:3.22

WORKDIR /app
RUN apk add --no-cache ca-certificates tzdata ffmpeg tar wget

COPY --from=builder /app/nexouyaduck /app/nexouyaduck
COPY --from=builder /app/bin /app/bin

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8080/ping >/dev/null || exit 1

CMD ["/app/nexouyaduck"]
