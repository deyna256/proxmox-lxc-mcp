FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 AS certs
FROM scratch
LABEL org.opencontainers.image.source="https://github.com/deyna256/proxmox-lxc-mcp"
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY proxmox-lxc-mcp /proxmox-lxc-mcp
COPY LICENSE-* /
USER 65532:65532
ENTRYPOINT ["/proxmox-lxc-mcp"]
