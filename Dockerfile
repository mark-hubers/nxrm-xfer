## nxrm-xfer container image.
##
## Two stages: build with the Go toolchain, ship on distroless/static - which
## carries CA certificates and a nonroot user and nothing else. That matches
## the binary's own philosophy: zero dependencies, so there is nothing in the
## image to patch except the binary itself.
##
## Multi-arch comes free: docker buildx sets TARGETARCH, and Go cross-compiles
## from it. One Dockerfile builds linux/amd64 and linux/arm64.

## The same Go as the toolchain line in go.mod. This image sets
## GOTOOLCHAIN=local, so go.mod cannot move it: with golang:1.25 the binary
## came out built with go1.25.14. Measured 2026-12-10. Change the two together.
FROM golang:1.27.5 AS build
ARG TARGETARCH
ARG VERSION=dev
## The commit date, the same stamp build-nxrm-xfer gives a binary. Without it
## the image reported its build date as "unknown".
ARG BUILT=unknown
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION -X main.built=$BUILT" \
    -o /nxrm-xfer ./cmd/nxrm-xfer

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /nxrm-xfer /usr/local/bin/nxrm-xfer
## Work happens under /work so a mounted volume has a predictable place.
WORKDIR /work
ENTRYPOINT ["/usr/local/bin/nxrm-xfer"]
CMD ["-h"]
