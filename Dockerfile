# syntax=docker/dockerfile:1

# ---- Build stage ----------------------------------------------------------
FROM golang:1.26-alpine AS builder

WORKDIR /src

# Cache module downloads independently of source changes.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Version injected into main.Version (see cmd/reddit-mcp-go/main.go).
# Override at build time: docker build --build-arg VERSION=1.2.3 .
ARG VERSION=docker

RUN CGO_ENABLED=0 go build \
    -trimpath \
    -ldflags "-s -w -X main.Version=${VERSION}" \
    -o /out/reddit-mcp-go \
    ./cmd/reddit-mcp-go

# ---- Runtime stage --------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/reddit-mcp-go /usr/local/bin/reddit-mcp-go

# Container default is the HTTP transport on port 3000. HOST must be
# 0.0.0.0 inside a container (the binary's own default of 127.0.0.1 would
# be unreachable through published ports).
ENV TRANSPORT_TYPE=httpStream \
    PORT=3000 \
    HOST=0.0.0.0

EXPOSE 3000

ENTRYPOINT ["/usr/local/bin/reddit-mcp-go"]
