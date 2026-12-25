# Build on the runner's own platform and cross-compile, so multi-arch images need no
# emulation.
# From Google's mirror of the official image: Docker Hub limits anonymous pulls.
FROM --platform=$BUILDPLATFORM mirror.gcr.io/library/golang:1.27 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api/ api/
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/manager ./cmd

FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.source="https://github.com/Ken501/proxmox-operator" \
      org.opencontainers.image.description="Kubernetes operator that creates and manages Proxmox VE VMs and joins them to the cluster" \
      org.opencontainers.image.licenses="GPL-3.0"
COPY --from=build --chmod=0555 /out/manager /manager
USER 65532:65532
ENTRYPOINT ["/manager"]
