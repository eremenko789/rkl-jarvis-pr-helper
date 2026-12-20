FROM debian:12

RUN apt-get update \
    && apt-get install -y --no-install-recommends git git-lfs ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && git lfs install --system \
    && mkdir -p /var/lib/webhook/mirrors

COPY bin/webhook-service-linux /usr/local/bin/webhook-service

ENTRYPOINT ["/usr/local/bin/webhook-service", "run", "-config", "/etc/webhook/config.yaml", "--debug"]
