# Benötigt Host-Netzwerk, da SSDP-Multicast nicht durch Docker-Netze geht:
#   docker run -d --name jellyfin-dlna --network host --restart always \
#     -v /etc/jellyfin-dlna/config.json:/etc/jellyfin-dlna/config.json:ro \
#     -v jellyfin-dlna:/var/lib/jellyfin-dlna jellyfin-dlna
FROM golang:1.27 AS build
WORKDIR /src
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/jellyfin-dlna ./cmd/jellyfin-dlna \
 && mkdir -p /out/state

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/jellyfin-dlna /jellyfin-dlna
COPY --from=build --chown=65534:65534 /out/state /var/lib/jellyfin-dlna
USER 65534:65534
VOLUME /var/lib/jellyfin-dlna
ENTRYPOINT ["/jellyfin-dlna"]
