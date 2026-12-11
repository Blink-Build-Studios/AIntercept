# The end-to-end suite's v2 Interceptor (test/interceptor/compose.yml), built
# from the aintercept module. Not part of the product image.
# digest published 2026-11-24
FROM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/e2e-interceptor ./internal/e2e/interceptor

# digest published 2026-08-21
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/e2e-interceptor /e2e-interceptor
ENTRYPOINT ["/e2e-interceptor"]
