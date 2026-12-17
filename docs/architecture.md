# Architecture

## Overview

The monitoring application is a single-binary daemon that runs multiple metric collectors concurrently and sends their output to the Datadog API, without a Datadog Agent. Each collector runs in its own goroutine and submits metrics through a shared channel to a central Datadog client. Logs go to Datadog through a zap sink (see [Logs](#logs)).

```
                          +-------------------+
                          |   config.yaml     |
                          +--------+----------+
                                   |
                          +--------v----------+
                          |  monitoring.Start  |
                          +--------+----------+
                                   |
              +--------------------+--------------------+
              |                    |                     |
     +--------v------+   +--------v------+   +----------v----+
     | Collector A   |   | Collector B   |   | Collector N   |
     | (goroutine)   |   | (goroutine)   |   | (goroutine)   |
     +--------+------+   +--------+------+   +----------+----+
              |                    |                     |
              |   measures.Gauge / Count / etc.         |
              |                    |                     |
              +--------------------+--------------------+
                                   |
                          +--------v----------+
                          |    ChanSeries     |
                          | (unbuffered chan) |
                          +--------+----------+
                                   |
                          +--------v----------+
                          | AggregationStore  |
                          | (merge by series) |
                          +--------+----------+
                                   |
                          +--------v----------+
                          | Datadog Client    |
                          | (zlib POST)       |
                          +--------+----------+
                                   |
                          +--------v----------+
                          | Datadog API       |
                          | /api/v1/series    |
                          +-------------------+
```

## Startup Sequence

1. **`main/main.go`** creates a context and the root Cobra command, and exits with code 1 when the command returns an error.
2. **`cmd/root.go`**:
   - parses the CLI flags;
   - reads the API key from `--datadog-api-key` or `DATADOG_API_KEY` (required), and the APP key from `--datadog-app-key` or `DATADOG_APP_KEY` (optional);
   - loads `--timezone` into `time.Local`;
   - writes the PID file;
   - starts the signal handling goroutine.
3. **`monitoring.NewMonitoring()`**:
   - Rejects an empty hostname, a send interval below 5s, malformed host tags, and host tags without an APP key.
   - Parses the YAML config file strictly via `catalog.ParseConfigFile()`, so unknown keys are errors.
   - Copies the hostname and host tags into the Datadog client config, then creates the client.
   - Registers the `datadog://zap` sink, builds the zap logger from `--log-level` and `--log-output`, replaces the global logger and redirects the standard library logger to it.
   - Creates the tagger.
4. **`monitoring.Start()`**:
   - Launches the Datadog client goroutine (`client.Run()`).
   - Launches the tagger purge goroutine: every hour, `Tagger.Purge(tagger.DefaultMaxAge)` removes the entities idle for 12h, at the latest after about 16h.
   - Logs a warning for each config entry that matches no registered collector.
   - Starts each configured collector instance in its own goroutine via `collector.RunCollection()`.
   - Sends a `client.up` metric, tagged with `commit:<sha>` and the tags the tagger holds for the hostname.
   - Waits for context cancellation, or for the first `RunCollection()` return of any collector, which is treated as fatal even when it returns no error.
   - On shutdown: sends `client.shutdown` synchronously (5s timeout), waits for the collectors to finish, then stops the Datadog client. The client flushes the pending series with a 5s timeout.

## Collector Lifecycle

### Periodic Collectors (`IsDaemon() == false`)

`RunCollection()` creates a ticker at `CollectInterval` and calls `Collect()` on each tick. The first collection happens one interval after start. A failed collection is logged and counted, and the next tick runs anyway.

Every 5 minutes it also emits meta-metrics, tagged with `collector:<name>` and the tags the tagger holds for the hostname:

- `collector.series` (count): series submitted by this collector during the last 5 minutes
- `collector.collections` (count, tagged `success:true/false`): collection attempts during the last 5 minutes

Both are deltas computed by `Measures.Count`. The first values arrive about 10 minutes after start, and zero deltas are not sent.

### Daemon Collectors (`IsDaemon() == true`)

`RunCollection()` calls `Collect()` once. The collector manages its own event loop internally (e.g., tailing a log file or polling with a custom interval). It must respect `ctx.Done()` for shutdown. Daemons get no meta-metrics. If `Collect()` returns before the context is done, even with a nil error, the whole process shuts down.

### Configuration Merging

Every collector constructor calls `collector.WithDefaults()`, which merges the YAML config with the collector defaults:
- **Options**: user options take priority; missing keys are filled from `DefaultOptions()`
- **Tags**: the YAML `tags:` are merged with `DefaultTags()`, without duplicates. Collectors return them through `collector.HostTags(conf)`: the host's tagger tags plus these tags, in a slice with no spare capacity, so each `append(c.Tags(), ...)` allocates and series built in a loop never share a backing array.
- **Interval**: the YAML interval is used if non-zero, otherwise `DefaultCollectInterval()`

## Host Tags

`--datadog-host-tags` are sent by a goroutine of the Datadog client, so the series loop never waits for them. The first update happens after the first successful series flush, once the host is known to Datadog, then every hour. The client calls `PUT /api/v1/tags/hosts/<hostname>`, which requires the APP key.

A failed update is retried after 1 minute, doubling up to 1 hour; a `404` is retried too, since a new host can take a moment to appear. A `400`, `401`, `403` or `413` stops the updates with an error log, because retrying can't fix the tags or the keys.

## Logs

With `datadog://zap` in `--log-output` (the default), the zap sink in `pkg/datadog/forward/` buffers the JSON log lines. It sends them to the Datadog Logs intake v2 (`/api/v2/logs`) as zlib-compressed JSON arrays of at most 1000 logs, the intake limit, in as many requests as needed:
- every minute, or as soon as 1MB is buffered;
- at exit, when `exit.Exit()` syncs the logger.

The sending happens in a background goroutine, outside zap's sink lock. When Datadog can't be reached, the unsent logs are kept and retried on the next minute, not sooner. The buffer keeps up to the newest 4MB: beyond that, the oldest lines are dropped, 512KB at a time, and a warning reports the dropped bytes after the next successful send. The logs of a request Datadog rejects for good (`400`, `401`, `403`, `413`) are dropped with an error log instead of being retried forever; the next requests wait for the next minute. The exit sync waits for an in-flight send, then sends what is left, within 45s.

The log keys are the ones the intake reads without a pipeline: `timestamp` (epoch milliseconds) for the date, `level` for the status, `message` for the body, and `host`, the Datadog host of the host tags. The `dpanic` and `panic` levels are written `critical` and `alert`: Datadog would read them as `debug` and `info`. A log is dated with the host's clock when it was written, not when it reached Datadog, which drops the logs older than 18 hours: the logs written before the clock is synced, like at boot on a router without a real-time clock, are lost, like the metrics.

## Signal Handling

The application registers OS signal handlers via `signals.NotifySignals()` from `github.com/JulienBalestra/dry`:

| Signal | Effect |
|--------|--------|
| `SIGUSR1` | Prints the tagger state (all entities and their tags) via `m.Tagger.Print()`, keeps running |
| `SIGUSR2` | Dumps all goroutine stacks to stdout, keeps running |
| `SIGHUP` | Ignored |
| `SIGINT`, `SIGTERM` | Cancel the context to trigger a graceful shutdown |

## Tagger System

The tagger (`pkg/tagger/`) provides dynamic tag enrichment across collectors. Each entity holds a short list of `key:value` tags, with one value per key, or several with `Add`:

```
entity -> ["key:value", ...]
```

Operations:
- **Add** - Append values for a key (supports multiple values per key per entity)
- **Update** - Replace all values for a key
- **Replace** - Replace all tags for an entity
- **Get / GetUnstable** - Retrieve tags (sorted / unsorted)
- **GetWithDefault / GetUnstableWithDefault** - Retrieve tags with fallback defaults for missing keys
- **GetIndexed** - Retrieve tags as a set
- **Stats / Print** - Count entities, keys and tags / print the whole store
- **Purge** - Remove the entities neither written nor read for at least a max age. It sweeps the entities at most every quarter of the max age and does nothing in between, so it is cheap to call often; an entity is never removed earlier than the max age. The daemon calls it every hour with `DefaultMaxAge` (12h), so the IPs, MACs and DNS clients of departed devices don't stay in memory forever. Without calls to `Purge`, entities are kept forever.

Tags are built with `NewTag(key, value)` (validated), `NewTagUnsafe(key, value)` or `CreateTags("key:value", ...)`.

Cross-collector enrichment example:
- `dnsmasq-dhcp` populates lease names for MAC/IP entities
- `network-arp` reads those tags to enrich ARP metrics with lease information
- `network-conntrack` reads both ARP and DHCP tags for connection tracking metrics

## Package Map

| Package | Responsibility |
|---------|---------------|
| `main/` | Entry point |
| `cmd/` | CLI flags and root Cobra command |
| `pkg/monitoring/` | Orchestrator: starts client and collectors, handles shutdown |
| `pkg/collector/` | Collector interface, `RunCollection()`, `WithDefaults()` |
| `pkg/collector/catalog/` | Factory map of all collectors, YAML config parsing |
| `pkg/collector/collectors/*/` | Individual collector implementations |
| `pkg/metrics/` | Sample, Series, Measures (gauge/count methods), AggregationStore |
| `pkg/datadog/` | HTTP client for Datadog API (series, logs, host tags) |
| `pkg/datadog/forward/` | Zap log sink that forwards logs to Datadog |
| `pkg/datadog/example/` | Example program using the Datadog client as a library (built in CI) |
| `pkg/tagger/` | Dynamic tag store: the key:value tags of each entity |
| `pkg/conntrack/` | Linux `/proc/net/ip_conntrack` parser |
| `pkg/macvendor/` | MAC address vendor lookup (generated database) |
| `pkg/macvendor/main/` | Generator of the MAC vendor database (`make generate`) |
