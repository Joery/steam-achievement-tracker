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
RUN apk add --no-cache ca-certificates && addgroup -S -g 10001 sat && adduser -S -D -H -u 10001 -G sat sat && mkdir -p /data/icons && chown sat:sat /data /data/icons && chmod 0700 /data /data/icons
COPY --from=build /sat /usr/local/bin/sat
COPY THIRD_PARTY_NOTICES.md /usr/share/doc/sat/THIRD_PARTY_NOTICES.md
USER 0:0
EXPOSE 8080
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/usr/local/bin/sat", "--container", "--healthcheck"]
ENTRYPOINT ["/usr/local/bin/sat", "--container"]
