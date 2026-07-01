# syntax=docker/dockerfile:1

# ---- Build stage ----
FROM golang:1.25 AS builder

# CGO is required for go-sqlite-lite (bundles sqlite3.c, no system lib needed).
# Don't hard-code GOOS/GOARCH — let Docker's build platform handle it.
ENV CGO_ENABLED=1

WORKDIR /src

# Cache module downloads — copy go.mod/go.sum first.
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of the source.
COPY . .

# Build a static-ish binary. CGO + sqlite3.c compiles to native code, so
# the binary still needs libc at runtime → use Debian slim (not scratch).
# -trimpath removes local paths from the binary.
# -ldflags '-s -w' strips debug info + DWARF for a smaller image.
RUN go build -trimpath -ldflags='-s -w' -o /goal ./cmd/server

# ---- Runtime stage ----
# Debian slim for CGO libc. ~80MB base, much smaller than the golang image.
FROM debian:bookworm-slim

# CA certs for outbound HTTPS (beacon collection, future SES calls).
# tini for proper signal handling (PID 1 zombie reaping).
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates tini && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /data

# Non-root user for security.
RUN useradd -r -u 1000 -d /data goal && chown goal:goal /data
USER goal

COPY --from=builder /goal /usr/local/bin/goal

EXPOSE 8080

# tini handles SIGINT/SIGTERM forwarding to the goal binary.
# -addr=:8080  listen on all interfaces
# -db=/data/goal.sqlite3  SQLite file in the mounted volume
ENTRYPOINT ["tini", "--"]
CMD ["goal", "-addr=:8080", "-db=/data/goal.sqlite3"]