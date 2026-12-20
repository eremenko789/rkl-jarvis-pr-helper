FROM golang:1.27.5 AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN date && go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o /out/webhook-service ./cmd/webhook-service

FROM ubuntu:noble

RUN apt-get update \
    && apt-get install -y --no-install-recommends git git-lfs ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && git lfs install --system

WORKDIR /app

COPY --from=builder /out/webhook-service /usr/local/bin/webhook-service
COPY config.example.yaml /etc/webhook/config.yaml
RUN mkdir -p /etc/webhook/backups /var/lib/webhook/mirrors && chmod 755 /etc/webhook /etc/webhook/backups /var/lib/webhook /var/lib/webhook/mirrors
# COPY certs/ /usr/local/share/ca-certificates
# RUN update-ca-certificates

ENV CONFIG_FILE=/etc/webhook/config.yaml

EXPOSE 8080 8081

ENTRYPOINT ["webhook-service", "run", "-config", "/etc/webhook/config.yaml", "--debug"]
