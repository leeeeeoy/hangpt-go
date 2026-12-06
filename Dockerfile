FROM golang:1.27.4-trixie AS build

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/hangpt ./cmd/api

FROM alpine:3.23

COPY --from=build /out/hangpt /usr/local/bin/hangpt
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/hangpt"]
