# One image for every Go service: the container's args pick the mode
# (`observer`, `certsvc`). Pinned Go toolchain (by digest) for reproducible
# builds. Go cross-compiles, so one build makes every platform's image natively
# (`docker buildx build --platform linux/amd64,linux/arm64`).
#
# The default target is the runtime image, `/aintercept` alone. The example
# Interceptors are a separate image, `--target examples` (aintercept-examples).
# digest published 2026-12-08; security exception: GO-2026-7037, GO-2026-7039, GO-2026-7049, GO-2026-7051, GO-2026-7052
FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/aintercept ./cmd/aintercept

FROM build AS build-examples
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/redact-interceptor ./examples/redact
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/rabbit-interceptor ./examples/rabbit

# The example Interceptors (docs/INTERCEPTOR.md), for trying the control-plane
# hook: redact by default, or --entrypoint /rabbit-interceptor. Both listen on
# :9100.
# digest published 2026-08-21
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS examples
COPY --from=build-examples /out/redact-interceptor /redact-interceptor
COPY --from=build-examples /out/rabbit-interceptor /rabbit-interceptor
ENTRYPOINT ["/redact-interceptor"]

# digest published 2026-08-21
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/aintercept /aintercept
# Runs as nonroot (uid 65532) per the distroless nonroot tag.
ENTRYPOINT ["/aintercept"]
