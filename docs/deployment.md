# Deployment

## Building

### Prerequisites

- Go 1.26+ (`go.mod`); CI builds with Go 1.27
- [staticcheck](https://staticcheck.dev) for `make lint` and [goimports](https://pkg.go.dev/golang.org/x/tools/cmd/goimports) for `make import`

### Build Targets

```bash
make build     # Native build to bin/monitoring (Linux or macOS)
make amd64     # Linux x86_64 to bin/monitoring-linux-amd64
make arm64     # Linux ARM64 (Raspberry Pi 4) to bin/monitoring-linux-arm64
make arm       # Linux ARM (DD-WRT routers) to bin/monitoring-linux-arm
make re        # clean, then build all of the above
```

`amd64`, `arm64` and `arm` always cross-compile for Linux (`GOOS=linux`). For a specific ARM version, set `GOARM`:

```bash
GOARM=7 make arm
```

The version and commit are embedded with ldflags: `github.com/JulienBalestra/dry/pkg/version.Version` gets `git describe --tags --always --dirty`, and `.Commit` gets the HEAD commit. `monitoring version` prints them.

#### macOS

`make build` works on macOS, which is handy for development. The `load`, `memory` and `uptime` collectors are Linux-only: elsewhere they build, but each collection logs a "not supported on this platform" error. Collectors that read `/proc` or `/sys` fail the same way. These errors are logged per collection and don't stop the process.

### Other Targets

```bash
make test           # go test -race; also regenerates pkg/collector/catalog/fixtures/gen-collectors.yaml
make fmt            # go fmt
make import         # goimports
make vet            # go vet
make lint           # staticcheck
make verify-fmt     # fmt, then fail if the working tree changed (CI)
make verify-import  # import, then fail if the working tree changed (CI)
make clean          # fmt, lint, import, test and vet, then remove bin/*
make generate       # Regenerate the MAC vendor database
```

`make generate` downloads the IEEE OUI list from `standards-oui.ieee.org` and writes `pkg/macvendor/generated/generated.go`; run it from the repository root. `go run pkg/macvendor/main/main.go -input oui.txt` uses a local copy of the list instead. The generated tables, a sorted array of prefixes and one string of vendor names, hold no pointers: the compiler initializes them statically, so they cost no heap, no startup time and no garbage collection work.

### CI

GitHub Actions (`.github/workflows/ci.yml`) runs `verify-fmt`, `verify-import`, `vet`, `lint` and `test`. It also builds the `amd64` (then runs `monitoring version`), `arm` and `arm64` binaries, and `pkg/datadog/example`.

## DD-WRT Router

Reference: `setups/dd-wrt/router/`

### Prerequisites

- DD-WRT router with SSH and USB storage enabled
- dnsmasq configured with `log-queries` and `log-facility=/tmp/dnsmasq.log`

### Build and Deploy

Copy the binary and the three setup files to the USB storage (`/tmp/mnt/sda1/`):

```bash
make arm
scp bin/monitoring-linux-arm root@192.168.1.1:/tmp/mnt/sda1/monitoring
scp setups/dd-wrt/router/{config.yaml,environment,monitoring.sh} root@192.168.1.1:/tmp/mnt/sda1/
ssh root@192.168.1.1 chmod +x /tmp/mnt/sda1/monitoring /tmp/mnt/sda1/monitoring.sh
```

### Files

- `monitoring` - the binary
- `config.yaml` - collector configuration
- `environment` - API keys
- `monitoring.sh` - startup script

### Environment File

```bash
export DATADOG_API_KEY="your-api-key"
export DATADOG_APP_KEY="your-app-key"
```

The APP key is required because `monitoring.sh` sets `--datadog-host-tags`.

### Startup Script

The `monitoring.sh` script kills any previous instance, sources the environment, and launches the binary:

```bash
#!/bin/sh

PID_FILE=/tmp/monitoring.pid
kill $(cat ${PID_FILE})

source /tmp/mnt/sda1/environment

exec /tmp/mnt/sda1/monitoring \
    --pid-file=${PID_FILE} \
    --datadog-host-tags=os:dd-wrt \
    --log-output=/tmp/mnt/sda1/monitoring.log,datadog://zap \
    --config-file=/tmp/mnt/sda1/config.yaml
```

### Auto-Start

In DD-WRT Administration > Commands, add as a startup script:

```bash
until /tmp/mnt/sda1/monitoring.sh;do sleep 1;done
```

The loop retries every second while the script fails, for example before the USB storage is mounted. `monitoring` exits 1 on error and 0 after a clean SIGINT/SIGTERM shutdown.

### Typical Collectors

```yaml
collectors:
  - name: datadog-client
  - name: dnsmasq-dhcp
  - name: dnsmasq-log
  - name: dnsmasq-queries
  - name: golang
  - name: load
  - name: memory
  - name: network-arp
  - name: network-conntrack
  - name: network-statistics
  - name: network-wireless
  - name: tagger
  - name: temperature-dd-wrt
  - name: uptime
  - name: wl
```

## DD-WRT Repeater Bridge

Reference: `setups/dd-wrt/repeater-bridge/`

Same deployment as the router, using the files from `setups/dd-wrt/repeater-bridge/`. It runs fewer collectors and no dnsmasq ones, since DHCP runs on the main router:

```yaml
collectors:
  - name: datadog-client
  - name: golang
  - name: load
  - name: memory
  - name: network-arp
  - name: network-conntrack
  - name: network-statistics
  - name: network-wireless
  - name: tagger
  - name: temperature-dd-wrt
  - name: uptime
  - name: wl
```

## Raspberry Pi with WireGuard

Reference: `setups/raspberry-pi-wireguard/`

### Build and Deploy

```bash
make arm64
sudo cp bin/monitoring-linux-arm64 /usr/local/bin/monitoring
sudo mkdir -p /etc/monitoring
sudo cp setups/raspberry-pi-wireguard/config.yaml /etc/monitoring/config.yaml
sudo cp setups/raspberry-pi-wireguard/environment /etc/monitoring/environment
sudo cp setups/raspberry-pi-wireguard/monitoring.service /etc/systemd/system/monitoring.service
```

### Environment File

```bash
DATADOG_API_KEY="your-api-key"
DATADOG_APP_KEY="your-app-key"
```

The APP key is required because the service sets `--datadog-host-tags`.

### Systemd Service

The service file (`monitoring.service`) runs the binary with auto-restart:

```ini
[Unit]
Description=monitoring
Documentation=https://github.com/JulienBalestra/monitoring

[Service]
Environment=DATADOG_API_KEY=
Environment=DATADOG_APP_KEY=
EnvironmentFile=/etc/monitoring/environment

ExecStart=/usr/local/bin/monitoring \
    --datadog-host-tags=os:2004.1 \
    --pid-file=/run/monitoring.pid \
    --log-output=stdout,datadog://zap \
    --config-file=/etc/monitoring/config.yaml
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

### Enable and Start

```bash
sudo systemctl enable --now monitoring
```

### Typical Collectors

```yaml
collectors:
  - name: datadog-client
  - name: load
  - name: golang
  - name: memory
  - name: network-arp
  - name: network-statistics
  - name: tagger
  - name: temperature-raspberry-pi
  - name: uptime
  - name: wireguard
```

## Development

Build natively and run with a small config:

```bash
make build
cat > config.local.yaml <<EOF
collectors:
  - name: golang
  - name: load
EOF
export DATADOG_API_KEY="your-api-key"
bin/monitoring \
    --config-file=config.local.yaml \
    --pid-file=/tmp/monitoring-dev.pid \
    --log-level=debug \
    --log-output=stdout
```

`setups/dev/config.yaml` runs only the `etcd` collector, which scrapes a local etcd at `http://127.0.0.1:2379/metrics`.

## Secrets

- Never commit real API keys. The `environment` files in `setups/` contain placeholder values.
- Use environment files or env vars to pass `DATADOG_API_KEY`, and `DATADOG_APP_KEY` when host tags are set.

## Logging

Output paths are configured via `--log-output` (comma-separated). The default is `stderr,datadog://zap`.

| Output | Description |
|--------|-------------|
| `stdout` / `stderr` | Standard output / error |
| `/path/to/file` | Append to a file |
| `datadog://zap` | Forward logs to the Datadog Logs API |

`datadog://zap` buffers the logs in memory and sends them to the Datadog Logs intake v2 every minute, or sooner once 1MB is buffered, and again on exit. While Datadog can't be reached, it retries every minute, keeps up to the newest 4MB and drops the oldest lines beyond that, 512KB at a time. The logs Datadog rejects for good, like with an invalid API key, are dropped with an error log.

Logs are JSON lines with the keys `timestamp` (epoch milliseconds), `level`, `message`, `c` (caller) and `host`, with zap's production sampling. Datadog reads the date, the status and the body of the logs from them, without a pipeline. Log levels: `debug`, `info`, `warn`, `error`, `dpanic`, `panic`, `fatal`; `dpanic` and `panic` are written `critical` and `alert`, statuses Datadog knows.

The logs are dated with the host's clock, and Datadog drops the logs older than 18 hours: on a router without a real-time clock, the logs written at boot before NTP syncs the clock are lost, like the metrics. So are the logs kept through an outage longer than 18 hours.

Data goes to the Datadog US1 site (`api.datadoghq.com`, `http-intake.logs.datadoghq.com`); there is no option for other sites.

## Datadog Dashboards

`setups/dd-wrt/datadog-dashboards/netgear-r6700-v3-network.json` is a dashboard for the DD-WRT router setup, to import into Datadog.
