# Build Guide

## Requirements

- Go 1.23 or later (`go version`)
- Git (optional at build time; used by `make` to stamp the version)

The server is pure Go, so builds need no C compiler and cross-compile from any platform.

## Build for this machine

```bash
git clone https://github.com/kunalmalvi/ai-codebase-brain.git
cd ai-codebase-brain
make build
./ai-codebase-brain --version
```

Without `make`:

```bash
go build -o ai-codebase-brain ./cmd/ai-codebase-brain
```

Install into `$(go env GOPATH)/bin`:

```bash
make install
# or, without cloning:
go install github.com/kunalmalvi/ai-codebase-brain/cmd/ai-codebase-brain@latest
```

## Make targets

| Target | What it does |
|--------|--------------|
| `make build` | Build `./ai-codebase-brain` for the current platform |
| `make install` | `go install` with the version stamped |
| `make test` | `go test ./...` |
| `make race` | Tests with the race detector |
| `make vet` | `go vet ./...` |
| `make check` | `vet`, `test`, and `race` |
| `make all` | Release builds for Windows, macOS, and Linux into `dist/` |
| `make windows`, `make macos`, `make linux` | Release builds for one OS (amd64 and arm64) |
| `make clean` | Remove `dist/` and the local binary |

## Release builds

```bash
./build.sh                    # macOS / Linux
.\build.ps1                   # Windows PowerShell
VERSION=1.2.0 ./build.sh      # set the version explicitly
.\build.ps1 -Version 1.2.0
```

Both scripts build for windows, darwin, and linux on amd64 and arm64, and write:

```
dist/ai-codebase-brain-<version>-<os>-<arch>[.exe]
```

## Versioning

The version shown by `--version` and reported to MCP clients comes from `main.version`. The Makefile and build scripts set it with:

```bash
go build -ldflags "-X main.version=1.2.0" -o ai-codebase-brain ./cmd/ai-codebase-brain
```

By default they use `git describe --tags --always --dirty`.

## Manual cross-compilation

```bash
GOOS=linux   GOARCH=amd64 go build -o dist/ai-codebase-brain-linux-amd64 ./cmd/ai-codebase-brain
GOOS=darwin  GOARCH=arm64 go build -o dist/ai-codebase-brain-darwin-arm64 ./cmd/ai-codebase-brain
GOOS=windows GOARCH=amd64 go build -o dist/ai-codebase-brain-windows-amd64.exe ./cmd/ai-codebase-brain
```

## Docker

A container is useful when a client runs servers through Docker. Mount the project and pass it with `--project`:

```dockerfile
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -ldflags "-s -w" -o /out/ai-codebase-brain ./cmd/ai-codebase-brain

FROM alpine:3.20
RUN apk add --no-cache git
COPY --from=build /out/ai-codebase-brain /usr/local/bin/ai-codebase-brain
ENTRYPOINT ["ai-codebase-brain"]
```

```bash
docker build -t ai-codebase-brain .
docker run --rm -i -v "$PWD:/project" -e HISTORY_DIR=/project/.ai-codebase-brain/history \
  ai-codebase-brain --project /project
```

`-i` keeps stdin open, which the stdio transport needs. Without `HISTORY_DIR` pointing at a mounted path, cross-project history is lost when the container exits.

## Continuous integration

`.github/workflows/ci.yml` runs on every push and pull request, on Linux, macOS, and Windows:

1. `go mod verify`
2. `go build ./...`
3. `go vet ./...`
4. `go test ./...` (plus `go test -race ./...` on Linux)
5. a smoke test that builds the binary and checks `--version` and that `--list-tools` prints 31 tools

## Troubleshooting

| Problem | Fix |
|---------|-----|
| `go: command not found` | Install Go and add its `bin` directory to `PATH` |
| `go.mod requires go >= 1.23` | Upgrade Go |
| `go install` puts the binary somewhere unexpected | It goes to `$GOBIN`, or `$(go env GOPATH)/bin` when `GOBIN` is unset |
| macOS blocks a downloaded binary | `xattr -d com.apple.quarantine ./ai-codebase-brain` |
