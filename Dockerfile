FROM golang:1.26-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api api
COPY internal internal
COPY cmd cmd
RUN CGO_ENABLED=0 GOMAXPROCS=2 go build -p 1 -trimpath -o /manager ./cmd/manager

FROM alpine:3.23
COPY --from=builder /manager /manager
USER 65532:65532
HEALTHCHECK CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/manager"]
