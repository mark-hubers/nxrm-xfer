## nxrm-xfer container image.
##
## Two stages: build with the Go toolchain, ship on distroless/static - which
## carries CA certificates and a nonroot user and nothing else. That matches
## the binary's own philosophy: zero dependencies, so there is nothing in the
## image to patch except the binary itself.
##
## Multi-arch comes free: docker buildx sets TARGETARCH, and Go cross-compiles
## from it. One Dockerfile builds linux/amd64 and linux/arm64.

FROM golang:1.25 AS build
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" \
    -o /nxrm-xfer ./cmd/nxrm-xfer

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /nxrm-xfer /usr/local/bin/nxrm-xfer
## Work happens under /work so a mounted volume has a predictable place.
WORKDIR /work
ENTRYPOINT ["/usr/local/bin/nxrm-xfer"]
CMD ["-h"]
