# GateFlow

GateFlow is a lightweight API gateway and traffic manager written in Go, built as a learning and
portfolio project.

> **Status: early development (Phase 0).** GateFlow currently starts an HTTP server with a
> liveness endpoint. It does **not** proxy or forward any requests yet.

## What works today

- JSON configuration with strict validation (unknown fields, `null`, repeated keys, bad addresses
  and bad timeouts are rejected before any port is opened).
- HTTP server with explicit timeouts, structured JSON logging and graceful shutdown on
  `SIGINT`/`SIGTERM`.
- `GET /healthz` liveness endpoint.

Everything else (routing, load balancing, health checks, rate limiting, circuit breakers,
authentication, metrics) is planned. See [ARCHITECTURE.md](ARCHITECTURE.md) and
[PROJECT_STATE.md](PROJECT_STATE.md).

## Prerequisites

- Go 1.26 or newer.
- Git.
- A compatible C compiler only if you want to run the race detector locally (`go test -race`);
  it is optional because Linux CI always runs it.

## Run

Linux / macOS:

```sh
go run ./cmd/gateflow -config configs/example.json
```

Windows (PowerShell):

```powershell
go run .\cmd\gateflow -config configs\example.json
```

Stop it with Ctrl+C; it finishes in-flight requests (up to `shutdown_timeout`) and exits.

## Health endpoint

```sh
curl -i http://127.0.0.1:8080/healthz
```

```text
HTTP/1.1 200 OK
Content-Type: application/json

{"status":"ok"}
```

`/healthz` reports that the process is alive. It says nothing about upstreams or forwarding
capability. Unknown paths return `404`; other methods on `/healthz` return `405` (`HEAD` works).

## Configuration

Pass a JSON file with `-config`. Every field is optional; defaults are shown in
[`configs/example.json`](configs/example.json).

| Field | Default | Meaning |
|---|---|---|
| `server.listen_addr` | `127.0.0.1:8080` | `host:port`; host is an IP literal, `localhost` or empty |
| `server.read_header_timeout` | `5s` | Time allowed to read request headers |
| `server.read_timeout` | `15s` | Time allowed to read the whole request |
| `server.write_timeout` | `30s` | Time allowed to write the response |
| `server.idle_timeout` | `1m` | Keep-alive idle limit |
| `server.shutdown_timeout` | `15s` | Grace period for in-flight requests on shutdown |

Field names match case-insensitively, and repeating a field (in any case) is an error, as is
writing `null`; omit a field to get its default. Durations are strings such as `"500ms"` or `"1m"`. Timeouts must be greater than zero and
`read_header_timeout` must not exceed `read_timeout`. The default binds to loopback only.

## Test

```sh
gofmt -l .          # must print nothing
go vet ./...
go test ./...
go test -race ./...  # requires cgo and a compatible C compiler; CI runs it on Linux
```
