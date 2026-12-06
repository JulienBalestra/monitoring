# Adding a Collector

This guide walks through implementing a new collector for the monitoring system.

## Prerequisites

- Go development environment
- Familiarity with the `Collector` interface in `pkg/collector/interface.go`

## Step-by-Step

### 1. Create the Package

Create a new directory under `pkg/collector/collectors/`. Use a category subdirectory if appropriate:

```
pkg/collector/collectors/<category>/<name>/
```

### 2. Implement the Collector

Use the `memory` collector as a minimal template for periodic collectors, or `dnsmasq/dnslogs` for daemon collectors. `memory` is Linux-only, see [Platform-Specific Collectors](#platform-specific-collectors).

```go
package mymetric

import (
    "context"
    "time"

    "github.com/JulienBalestra/monitoring/pkg/collector"
    "github.com/JulienBalestra/monitoring/pkg/metrics"
)

const CollectorName = "my-metric"

type MyMetric struct {
    conf     *collector.Config
    measures *metrics.Measures
}

func NewMyMetric(conf *collector.Config) collector.Collector {
    return collector.WithDefaults(&MyMetric{
        conf:     conf,
        measures: metrics.NewMeasures(conf.MetricsClient.ChanSeries),
    })
}

func (c *MyMetric) DefaultOptions() map[string]string {
    return map[string]string{
        "some-option": "default-value",
    }
}

func (c *MyMetric) DefaultCollectInterval() time.Duration {
    return time.Second * 30
}

func (c *MyMetric) DefaultTags() []string {
    return []string{
        "collector:" + CollectorName,
    }
}

func (c *MyMetric) Config() *collector.Config {
    return c.conf
}

func (c *MyMetric) IsDaemon() bool {
    return false
}

func (c *MyMetric) Name() string {
    return CollectorName
}

func (c *MyMetric) Tags() []string {
    return collector.HostTags(c.conf)
}

func (c *MyMetric) SubmittedSeries() float64 {
    return c.measures.GetTotalSubmittedSeries()
}

func (c *MyMetric) Collect(ctx context.Context) error {
    now := time.Now()
    tags := c.Tags()

    // Collect your metric value
    value := 42.0

    c.measures.GaugeDeviation(&metrics.Sample{
        Name:  "my.metric.name",
        Value: value,
        Time:  now,
        Host:  c.conf.Host,
        Tags:  tags,
    }, c.conf.CollectInterval*2)

    return nil
}
```

#### Platform-Specific Collectors

The binary must build on every platform: `make build` is used on macOS, and CI cross-builds for Linux. A collector that needs Linux-only APIs (e.g. `syscall.Sysinfo`) is split in two files, like `load`, `memory` and `uptime`:

- `<name>.go` starts with `//go:build linux` and holds the real implementation.
- `<name>_other.go` starts with `//go:build !linux`. It declares the same `CollectorName`, constructor, defaults and methods, and its `Collect()` returns an error such as `fmt.Errorf("memory collector is not supported on this platform")`.

### 3. Register in the Catalog

Add the import and entry in `pkg/collector/catalog/catalog.go`:

```go
import (
    mymetric "github.com/JulienBalestra/monitoring/pkg/collector/collectors/<category>/<name>"
)

func CollectorCatalog() map[string]func(*collector.Config) collector.Collector {
    return map[string]func(*collector.Config) collector.Collector{
        // ... existing collectors ...
        mymetric.CollectorName: mymetric.NewMyMetric,
    }
}
```

`TestGenerateCollectorConfigFile` builds every registered collector with only `Tagger` and `MetricsClient` set (no `Host`, nil `Options`), so the constructor must not panic on that config. The test then rewrites `pkg/collector/catalog/fixtures/gen-collectors.yaml`, the file behind the root `config.yaml`, with the collector defaults. Run `make test` and commit the regenerated fixture.

### 4. Write Tests

Add unit tests alongside your collector. See existing patterns:
- `pkg/collector/collectors/wl/wl_test.go` - parsing command output
- `pkg/conntrack/conntrack_test.go` - parsing file formats
- `pkg/tagger/tags_test.go` - tag operations

```bash
go test -v -race ./pkg/collector/collectors/<category>/<name>/...
```

Before pushing, run what CI runs:

```bash
make test vet lint verify-fmt verify-import
```

### 5. Add to Config and Test

Add your collector to a config YAML to test end-to-end:

```yaml
collectors:
  - name: my-metric
    options:
      some-option: "custom-value"
    tags:
      - "env:dev"
```

### 6. Document It

Add a row to the quick reference table and a section to [docs/collectors.md](collectors.md): mode, default interval, platform, options, metrics and tags.

## Choosing the Right Metric Method

| Method | Use When | Example |
|--------|----------|---------|
| `Gauge` | Value always changes and every reading matters | uptime seconds |
| `GaugeDeviation` | Value may be stable; skip unchanged values | memory usage, temperature |
| `Count` | Monotonically increasing counter | bytes transferred, request counts |
| `CountWithNegativeReset` | Counter that can reset to zero | WireGuard transfer bytes |
| `Incr` | Value already is a delta per collection (sent from the second call) | DNS queries from log lines |

`GaugeDeviation` is the most commonly used method. Pass a `maxAge` (typically `c.conf.CollectInterval*2`) to force-send even if unchanged.

## Periodic vs Daemon Collectors

### Periodic (`IsDaemon() == false`)

The framework calls `Collect()` on a ticker. Just implement a single collection pass:

```go
func (c *MyMetric) Collect(ctx context.Context) error {
    // Read data, submit metrics, return
    return nil
}
```

### Daemon (`IsDaemon() == true`)

`Collect()` runs for the lifetime of the context. You manage your own loop:

```go
func (c *MyMetric) Collect(ctx context.Context) error {
    ticker := time.NewTicker(c.conf.CollectInterval)
    defer ticker.Stop()
    for {
        select {
        case <-ctx.Done():
            return nil
        case <-ticker.C:
            // collect and submit
        }
    }
}
```

Use daemon mode when you need to tail files, maintain persistent connections, or handle events. Only return when the context is done: when a daemon's `Collect()` returns, even with a nil error, the whole process shuts down.

## Using the Tagger

### Enriching Tags for Other Collectors

Store tags so other collectors can look them up:

```go
tag, _ := tagger.NewTag("lease", "my-device-name")
c.conf.Tagger.Update("192.168.1.100", tag)
```

### Consuming Tags from Other Collectors

Read tags stored by other collectors:

```go
tags := c.conf.Tagger.GetUnstable("192.168.1.100")
// Returns e.g. ["lease:my-device-name", "vendor:Apple"]
```

Use `GetUnstableWithDefault` to provide fallback tags when an entity is not found:

```go
defaultTag := tagger.NewTagUnsafe("lease", tagger.MissingTagValue)
tags := c.conf.Tagger.GetUnstableWithDefault("192.168.1.100", defaultTag)
```

### Cross-Collector Enrichment Pattern

This is a key architectural pattern:
1. `dnsmasq-dhcp` reads lease files and stores `lease:<hostname>` tags for MAC/IP entities
2. `network-arp` reads those tags when reporting ARP entries, adding lease context
3. `network-conntrack` reads both ARP and DHCP tags for connection tracking metrics

## Interface Checklist

- [ ] `Config()` - return stored config
- [ ] `Name()` - return `CollectorName` constant
- [ ] `IsDaemon()` - false for periodic, true for long-running
- [ ] `DefaultOptions()` - map of option keys to default values
- [ ] `DefaultCollectInterval()` - sensible default duration
- [ ] `DefaultTags()` - at minimum `[]string{"collector:" + CollectorName}`
- [ ] `Tags()` - standard: `collector.HostTags(c.conf)`, the host's tagger tags plus the configured tags, with no spare capacity so `append(c.Tags(), ...)` in a loop is safe
- [ ] `SubmittedSeries()` - return `c.measures.GetTotalSubmittedSeries()`
- [ ] `Collect(ctx)` - the core collection logic
