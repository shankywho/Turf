# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/turf-server ./cmd/server

FROM alpine:3.21

RUN apk add --no-cache ca-certificates \
    && adduser -D -u 10001 -H -s /sbin/nologin turf

COPY --from=builder /out/turf-server /usr/local/bin/turf-server

USER turf

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/turf-server"]
