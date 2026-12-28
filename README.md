# Steam Achievement Tracker
Self-hosted Steam Achievement Tracker (SAT) written in Go and deployable with Docker.

## Features
- Full Steam library sync and automatic tracking of completed games.
- Previously completed games remain tracked when new achievements are added.
- Manually add incomplete games from your library or by Steam App ID.
- Track achievement totals, progress, completion status and the date of the last achievement.
- Locally stored Steam game icons.
- Searchable and sortable dashboard with status filters and a light/dark toggle.
- Annual achievement completion statistics.
- CSV import and export with duplicate App ID validation.
- Achievement set tracking, including DLC achievements when available.
- Hide and unhide games.
- Encrypted Steam API key storage.

## Getting Started

### Installation
Download [compose.yaml](compose.yaml) or clone the repository:
```sh
git clone https://github.com/Joery/steam-achievement-tracker.git
cd steam-achievement-tracker
```

Start SAT:
```sh
docker compose up -d
```

Open `http://localhost:8080` and complete the initial setup.

### Reverse Proxy
By default, SAT is accessible on `127.0.0.1:8080` on the Docker host. Configure your reverse proxy to provide access over HTTPS.

If you are not using a reverse proxy and want to access SAT from another device on your network, change the port mapping in `compose.yaml` to:
```yaml
ports:
  - "8080:8080"
```

### Updating
Pull the latest image and recreate the container:
```sh
docker compose pull
docker compose up -d
```

Docker images are published to GitHub Container Registry (GHCR) for AMD64 and ARM64.

Use `latest` for the latest stable release, or specify a version tag to stay on a particular release. Prereleases are published under the `beta` tag when available.

## Development

### Build your own Docker image
```sh
git clone https://github.com/Joery/steam-achievement-tracker.git
cd steam-achievement-tracker
docker compose -f compose-dev.yaml up -d --build
```

### Run locally with Go
Use the Go version specified in `go.mod`.

```sh
go run . -data ./data -listen 127.0.0.1:8080
```

### Testing
```sh
go test -race -count=1 -v -cover ./...
go vet ./...
```

Automated tests run through GitHub Actions. Docker images are built and published when a release is published.

## Contributing
Contributions are welcome. If you find any issues or have improvements, you can create an [issue](https://github.com/Joery/steam-achievement-tracker/issues) or [pull request](https://github.com/Joery/steam-achievement-tracker/pulls).

## License
This repo is licensed under the [GNU General Public License v3.0](LICENSE). [Bootstrap](https://github.com/twbs/bootstrap) and [Bootstrap Icons](https://github.com/twbs/icons) are licensed under MIT. Not affiliated with Valve or Steam.
