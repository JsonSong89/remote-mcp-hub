# syntax=docker/dockerfile:1

FROM golang:1.27-alpine AS builder

WORKDIR /src
ENV CGO_ENABLED=0 GOWORK=off

# protocol is referenced by server/go.mod via a local replace directive.
COPY protocol/ ./protocol/
COPY server/go.mod server/go.sum ./server/

WORKDIR /src/server
RUN go mod download

COPY server/ ./
RUN go build -trimpath -ldflags="-s -w" -o /out/rmcp-server ./cmd/rmcp-server

FROM alpine:3.22

RUN apk add --no-cache ca-certificates wget \
    && addgroup -S rmcp \
    && adduser -S -G rmcp rmcp

COPY --from=builder /out/rmcp-server /usr/local/bin/rmcp-server

USER rmcp
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/rmcp-server"]
