# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w \
      -X github.com/vasyakrg/traefik-forwarder/internal/buildinfo.Version=${VERSION} \
      -X github.com/vasyakrg/traefik-forwarder/internal/buildinfo.Commit=${COMMIT} \
      -X github.com/vasyakrg/traefik-forwarder/internal/buildinfo.Date=${DATE}" \
    -o /out/tfwd ./cmd/tfwd

# distroless: CA-сертификаты и nonroot (65532), без shell.
FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/vasyakrg/traefik-forwarder"
LABEL org.opencontainers.image.description="Self-hosted HTTP tunnels through Traefik dynamic routing"
COPY --from=build /out/tfwd /tfwd
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/tfwd", "-healthcheck"]
ENTRYPOINT ["/tfwd"]
CMD ["-config", "/etc/tfwd/config.yaml"]
