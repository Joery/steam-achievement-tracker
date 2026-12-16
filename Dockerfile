FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.25 AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
COPY web ./web
RUN CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go vet ./...
ARG TARGETOS
ARG TARGETARCH
ARG SAT_VERSION
ARG SAT_RELEASE_CHANNEL
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w ${SAT_VERSION:+-X main.version=$SAT_VERSION} ${SAT_RELEASE_CHANNEL:+-X main.releaseChannel=$SAT_RELEASE_CHANNEL}" -o /sat .

FROM alpine:3.25.0
LABEL org.opencontainers.image.source="https://github.com/Joery/steam-achievement-tracker"
RUN apk add --no-cache ca-certificates && addgroup -S -g 10001 sat && adduser -S -D -H -u 10001 -G sat sat && mkdir -p /data/icons && chown -R sat:sat /data
COPY --from=build /sat /usr/local/bin/sat
USER 10001:10001
EXPOSE 8080
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/sat", "-data", "/data", "-listen", ":8080"]
