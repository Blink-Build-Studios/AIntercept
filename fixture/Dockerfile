# digest published 2026-11-24
FROM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build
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
