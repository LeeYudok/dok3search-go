# Build the Go server and SPA for Kubernetes.
#
# The base images are pinned by digest, so that a moved tag does not change the
# image. Update the digests to take their security fixes.

FROM node:22-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e AS frontend
WORKDIR /build/frontend
COPY frontend/package.json frontend/pnpm-lock.yaml ./
# corepack takes the pnpm version from packageManager in package.json.
RUN corepack enable && pnpm install --frozen-lockfile
COPY frontend/ ./
COPY docs/index.md /build/docs/index.md
RUN pnpm run build

# The documentation site. Its build checks links to other files of the repository.
FROM node:22-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e AS manual
ENV ASTRO_TELEMETRY_DISABLED=1
WORKDIR /build
COPY website/package.json website/pnpm-lock.yaml website/
RUN corepack enable && cd website && pnpm install --frozen-lockfile
COPY . .
RUN cd website && pnpm run build

FROM golang:1.26-bookworm@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0 AS backend
WORKDIR /build
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
    go build -trimpath -ldflags='-s -w' -o /out/dok3search ./cmd/dok3search

# nk (narak-go) converts HWP, HWPX, Office and PDF files to Markdown. Point
# NARAK_REPO at a mirror to build without reaching github.com.
FROM golang:1.27-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS narak
ARG NARAK_REPO=https://github.com/LeeYudok/narak-go.git
# The commit of nk 0.7.0.
ARG NARAK_COMMIT=da95dfe9ff4f54b1e1bfadb08cf721478d721b4b
WORKDIR /build
RUN git init -q . \
    && git fetch -q --depth 1 "$NARAK_REPO" "$NARAK_COMMIT" \
    && git checkout -q FETCH_HEAD \
    && CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
       go build -trimpath -ldflags='-s -w' -o /out/nk ./cmd/nk \
    && /out/nk --version

FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS runtime
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 dok3 \
    && useradd --uid 10001 --gid 10001 --home-dir /app --no-create-home --shell /usr/sbin/nologin dok3 \
    && install -d -o dok3 -g dok3 /data
WORKDIR /app
COPY --from=backend /out/dok3search /usr/local/bin/dok3search
COPY --from=narak /out/nk /usr/local/bin/nk
COPY --chown=dok3:dok3 --from=frontend /build/frontend/dist /app/frontend/dist
COPY --chown=dok3:dok3 --from=manual /build/website/dist /app/manual
COPY --chown=dok3:dok3 frontend/src/samples /app/knowledge/samples
COPY --chown=dok3:dok3 docs /app/knowledge/manual
RUN chmod -R a+rX /app/knowledge /app/frontend/dist /app/manual
ENV DOK3_BIND=0.0.0.0 \
    DOK3_PORT=8080 \
    DOK3_STATIC_DIR=/app/frontend/dist \
    DOK3_MANUAL_DIR=/app/manual \
    DOK3_DESIGN_DIR=/app/knowledge/samples/design \
    DOK3_SOURCE_DIR=/app/knowledge \
    DOK3_DATA_DIR=/data/go \
    DOK3_ALLOW_NON_LOOPBACK_BIND=true
USER dok3:dok3
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/dok3search"]
