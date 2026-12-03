# syntax=docker/dockerfile:1

FROM golang:1.22-alpine AS builder
WORKDIR /src

COPY go.mod go.sum* ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/cookie-bridge-server ./cmd/server

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app

COPY --from=builder /out/cookie-bridge-server /usr/local/bin/cookie-bridge-server

EXPOSE 8080
ENTRYPOINT ["cookie-bridge-server"]
CMD ["serve", "--config", "/app/config.json"]
