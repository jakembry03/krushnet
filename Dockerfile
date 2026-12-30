# syntax=docker/dockerfile:1

# ---- web UI ----
FROM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

# ---- Go binary ----
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/krushnet ./cmd/krushnet

# ---- runtime ----
# Runs as root inside the container because DHCP needs raw-socket and
# bind-to-device privileges; docker-compose.yml drops every other capability.
FROM gcr.io/distroless/static-debian12
COPY --from=build /out/krushnet /usr/local/bin/krushnet
ENV KRUSHNET_CONFIG=/etc/krushnet/config.yaml KRUSHNET_DATA_DIR=/data
VOLUME /data
ENTRYPOINT ["/usr/local/bin/krushnet"]
