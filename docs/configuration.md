# Configuration

## CLI Flags

The descriptions are the `monitoring --help` text.

| Flag | Short | Default | Description |
|------|-------|---------|-------------|
| `--config-file` | `-c` | `/etc/monitoring/config.yaml` | YAML file listing the collectors to run |
| `--datadog-api-key` | `-i` | `""` | Datadog API key, defaults to $DATADOG_API_KEY (required) |
| `--datadog-app-key` | `-p` | `""` | Datadog APP key, defaults to $DATADOG_APP_KEY (required with --datadog-host-tags) |
| `--datadog-client-send-interval` | | `35s` | interval between two sends to the Datadog API, >= 5s |
| `--datadog-host-tags` | | none | Datadog host tags, comma-separated key:value (requires the APP key) |
| `--hostname` | | `os.Hostname()`, lowercased | host name reported on metrics and logs |
| `--log-level` | | `info` | log level: debug, info, warn, error, dpanic, panic, fatal |
| `--log-output` | | `stderr,datadog://zap` | comma-separated log outputs: stdout, stderr, a file path, datadog://zap |
| `--pid-file` | | `/tmp/monitoring.pid` | file to write process id |
| `--timezone` | | `Local` | IANA timezone, e.g. UTC or Europe/Paris |

- The API key is always required. The APP key is only needed to send `--datadog-host-tags`.
- Host tags are sent through the Datadog host tags API after the first successful series send, once the host exists in Datadog, then every hour. Failures are retried with backoff; an invalid APP key (`401`/`403`) stops the updates with an error log.
- See [Deployment](deployment.md#logging) for what `datadog://zap` does.

## Commands

| Command | Description |
|---------|-------------|
| `monitoring` | Run the collectors from `--config-file` |
| `monitoring version` | Print the package, version, commit and Go version |
| `monitoring help`, `monitoring completion` | Cobra help and shell completion scripts |

`monitoring` exits 1 on error, and 0 after a SIGINT/SIGTERM shutdown.

## Environment Variables

| Variable | Description |
|----------|-------------|
| `DATADOG_API_KEY` | Datadog API key, used when `--datadog-api-key` is empty |
| `DATADOG_APP_KEY` | Datadog APP key, used when `--datadog-app-key` is empty |

## Configuration File (YAML)

The config file lists the collectors to run. A collector not listed in the file is not started. Names that match no collector are logged as a warning and ignored.

### Structure

```yaml
collectors:
  - name: <collector-name>       # required: a collector from the catalog
    interval: <duration>          # optional: overrides collector's default interval
    options:                      # optional: merged with collector's default options
      key: "value"                # option values are strings
    tags:                         # optional: merged with collector's default tags
      - "key:value"
```

Parsing is strict: an unknown key (for example `option:` instead of `options:`) or a duplicate key stops the startup.

### Example

```yaml
collectors:
  - name: load
  - name: memory
  - name: uptime
  - name: golang
  - name: network-arp
  - name: network-statistics
  - name: tagger
  - name: datadog-client
  - name: wireguard
  - name: temperature-raspberry-pi
```

### Multiple Instances

A collector can appear multiple times in the config for different targets:

```yaml
collectors:
  - name: ping
    options:
      target: "1.1.1.1"
    tags:
      - "provider:cloudflare"
  - name: ping
    options:
      target: "8.8.8.8"
    tags:
      - "provider:google"
```

`ping` already tags its series with `target:<target>` and `ip:<ip>`.

### Generated Default Config

The root `config.yaml` is a symlink to `pkg/collector/catalog/fixtures/gen-collectors.yaml`. It lists every collector with its default options, interval and tags, including the WIP `bluetooth` and `acaia-lunar` ones. Use it as a reference, not as a config to run as-is.

`TestGenerateCollectorConfigFile` regenerates it, so `make test` updates the fixture after a collector's defaults change. `make generate` regenerates the MAC vendor database, not this file.

## Setup Examples

Pre-built configurations are available in `setups/`:

- **`setups/dd-wrt/router/`** - DD-WRT router with dnsmasq, network, and temperature collectors ([README](../setups/dd-wrt/router/README.md))
- **`setups/dd-wrt/repeater-bridge/`** - DD-WRT in repeater bridge mode
- **`setups/dd-wrt/datadog-dashboards/`** - Datadog dashboard for the router
- **`setups/raspberry-pi-wireguard/`** - Raspberry Pi with WireGuard, systemd service
- **`setups/dev/`** - etcd collector only, needs a local etcd
