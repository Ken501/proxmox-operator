# Build on the runner's own platform and cross-compile, so multi-arch images need no
# emulation.
# From Google's mirror of the official image: Docker Hub limits anonymous pulls.
FROM --platform=$BUILDPLATFORM mirror.gcr.io/library/golang:1.27@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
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
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/ ./cmd ./cmd/ui && mv /out/cmd /out/manager

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
LABEL org.opencontainers.image.source="https://github.com/Ken501/proxmox-operator" \
      org.opencontainers.image.description="Kubernetes operator that creates and manages Proxmox VE VMs and joins them to the cluster" \
      org.opencontainers.image.licenses="GPL-3.0"
COPY --from=build --chmod=0555 /out/manager /out/ui /
USER 65532:65532
ENTRYPOINT ["/manager"]
