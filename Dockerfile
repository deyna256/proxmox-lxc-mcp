FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS certs
FROM scratch
LABEL org.opencontainers.image.source="https://github.com/deyna256/proxmox-lxc-mcp"
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY proxmox-lxc-mcp /proxmox-lxc-mcp
COPY LICENSE-* /
USER 65532:65532
ENTRYPOINT ["/proxmox-lxc-mcp"]
