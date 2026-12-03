# Game Server Agent image. One image for every role:
#   agent (default):  docker run ... ghcr.io/chezokid44/gsagent
#   panel only:       ... ghcr.io/chezokid44/gsagent panel --listen 0.0.0.0:8660
#   VPS relay:        ... ghcr.io/chezokid44/gsagent relay
# See docs/INSTALL.md for compose files.
FROM --platform=$BUILDPLATFORM golang:1.24-bookworm AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" -o /out/gsagent ./cmd/gsagent

FROM debian:bookworm-slim
# Game servers are downloaded at runtime (Minecraft brings its own Java).
# These libraries cover the common ones: OpenTTD, SteamCMD (32-bit libc on
# x86-64) and most Linux dedicated servers.
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates tzdata procps \
      libstdc++6 libgcc-s1 libgomp1 libglib2.0-0 zlib1g liblzma5 libcurl4 libfontconfig1 libfreetype6 libpng16-16 libicu72; \
    if [ "$(dpkg --print-architecture)" = amd64 ]; then \
      dpkg --add-architecture i386; apt-get update; \
      apt-get install -y --no-install-recommends lib32gcc-s1 lib32stdc++6; \
    fi; \
    rm -rf /var/lib/apt/lists/*; \
    useradd --system --uid 1000 --user-group --home-dir /data --shell /usr/sbin/nologin gsagent; \
    mkdir /data && chown gsagent:gsagent /data
COPY --from=build /out/gsagent /usr/local/bin/gsagent
USER gsagent
ENV GSAGENT_DATA=/data
VOLUME /data
WORKDIR /data
# 8650 agent API + panel, 8660 panel-only, 7835 relay tunnel.
EXPOSE 8650 8660 7835
ENTRYPOINT ["gsagent"]
CMD ["serve", "--listen", "0.0.0.0:8650"]
