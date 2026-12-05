# Ulmetry images: the server (default target) and the agent.
#
#   docker build -t ulmetry/server .
#   docker build -t ulmetry/agent --target agent .
#
# Both are static binaries on a distroless base (no shell, no package manager).

# --- dashboard ---
FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# --- Go binaries ---
FROM golang:1.27-alpine AS build
ARG VERSION=docker
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags "-s -w -X github.com/praveshphp/ulmetry/internal/version.Version=${VERSION}" -o /out/ulm-agent ./cmd/ulm-agent \
 && mkdir -p internal/agentdist/bin \
 && GOARCH=amd64 go build -trimpath -ldflags "-s -w -X github.com/praveshphp/ulmetry/internal/version.Version=${VERSION}" -o internal/agentdist/bin/ulm-agent-linux-amd64 ./cmd/ulm-agent \
 && GOARCH=arm64 go build -trimpath -ldflags "-s -w -X github.com/praveshphp/ulmetry/internal/version.Version=${VERSION}" -o internal/agentdist/bin/ulm-agent-linux-arm64 ./cmd/ulm-agent \
 && go build -trimpath -tags agentdist -ldflags "-s -w -X github.com/praveshphp/ulmetry/internal/version.Version=${VERSION}" -o /out/ulm-server ./cmd/ulm-server

# --- agent image ---
# Runs as root to read the host's /proc and the Docker socket (mounted read-only).
FROM gcr.io/distroless/static-debian12 AS agent
COPY --from=build /out/ulm-agent /ulm-agent
ENV ULM_PROC_ROOT=/host/proc ULM_SYS_ROOT=/host/sys ULM_STATE_DIR=/state
VOLUME /state
ENTRYPOINT ["/ulm-agent", "-config", "/etc/ulmetry/agent.yaml"]

# --- server image (default) ---
FROM gcr.io/distroless/static-debian12:nonroot AS server
COPY --from=build /out/ulm-server /ulm-server
VOLUME /data
EXPOSE 8080 4317 4318
ENTRYPOINT ["/ulm-server", "serve", "-data", "/data"]
