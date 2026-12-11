# digest published 2026-12-08; security exception: GO-2026-7037, GO-2026-7039, GO-2026-7049, GO-2026-7051, GO-2026-7052
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
WORKDIR /src
COPY go.mod ./
# Fixture has no external deps; go.sum may be absent.
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/fixture ./cmd/fixture

# digest published 2026-08-21
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/fixture /fixture
EXPOSE 8443
ENTRYPOINT ["/fixture"]
