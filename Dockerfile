# syntax=docker/dockerfile:1

FROM golang:1.25-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/antorc ./cmd/antorc

FROM debian:bookworm-slim
ARG TARGETARCH
ARG DUCKDB_VERSION=v1.5.5

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl wget tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && case "${TARGETARCH}" in \
         amd64|arm64) ;; \
         *) echo "unsupported TARGETARCH: ${TARGETARCH}" && exit 1 ;; \
       esac \
    && curl -fsSL "https://github.com/duckdb/duckdb/releases/download/${DUCKDB_VERSION}/duckdb_cli-linux-${TARGETARCH}.gz" -o /tmp/duckdb.gz \
    && gunzip -c /tmp/duckdb.gz > /usr/local/bin/duckdb \
    && rm -f /tmp/duckdb.gz \
    && chmod +x /usr/local/bin/duckdb \
    && duckdb -light-mode --version

WORKDIR /app

COPY --from=builder /out/antorc /usr/local/bin/antorc
COPY configs ./configs
COPY data ./data

EXPOSE 8080
ENTRYPOINT ["antorc"]
CMD ["serve", "--addr", ":8080"]
