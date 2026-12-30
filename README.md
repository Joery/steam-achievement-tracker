# Steam Achievement Tracker
Self-hosted Steam Achievement Tracker (SAT) written in Go and deployable with Docker.

## Features
- Automatic tracking of 100% completed Steam games.
- Previously completed games are flagged for recompletion when new achievements are added.
- Full Steam library sync with configurable automatic sync intervals and individual game refreshes.
- Support for private Steam profiles using your own Steam API key, where permitted by Steam.
- Track achievement totals, completion percentages and the date of the last unlocked achievement.
- Individual achievement set tracking, including base game and DLC achievements where available.
- Separate Steam-recognised completion status and full 100% completion tracking.
- Manually add incomplete games from your library or by Steam App ID.
- Searchable and sortable dashboard with status filters and light and dark modes.
- Annual completion statistics for games and additional achievement sets.
- Hide games from the main dashboard, statistics and exports while keeping them in sync.
- CSV import and export.
- Password protection and encrypted Steam API key storage.

![Steam Achievement Tracker](.github/dashboard.png)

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
