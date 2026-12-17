# Library Usage

The `datadog`, `datadog/forward`, `metrics`, and `tagger` packages can be imported independently into your own Go programs to send metrics and logs straight to the Datadog API, without a Datadog Agent. You don't need to run the full monitoring daemon to use them.

## Quick Start

Full example at `pkg/datadog/example/example.go`:

```go
package main

import (
    "context"
    "sync"
    "time"

    "github.com/JulienBalestra/monitoring/pkg/datadog"
    "github.com/JulienBalestra/monitoring/pkg/metrics"
)

func main() {
    ctx, cancel := context.WithTimeout(context.TODO(), time.Minute*2)
    defer cancel()

    // 1. Create a client
    c := datadog.NewClient(&datadog.Config{
        Host:          "my-host",
        DatadogAPIKey: "your-api-key",
        DatadogAPPKey: "your-app-key",
        SendInterval:  time.Second * 60,
    })

    // 2. Build a series manually
    series := []metrics.Series{
        {
            Metric: "custom.metrics",
            Points: [][2]float64{
                {float64(time.Now().Unix()), 42},
            },
            Type: metrics.TypeGauge,
            Host: "my-host",
            Tags: []string{"env:production"},
        },
    }

    // 3. Send synchronously
    _ = c.SendSeries(ctx, series)

    // 4. Or run the client in the background for aggregation
    wg := sync.WaitGroup{}
    defer wg.Wait()
    wg.Add(1)
    go func() {
        c.Run(ctx)
        wg.Done()
    }()

    // 5. Feed metrics via the channel - the client aggregates before sending
    ticker := time.NewTicker(time.Second * 30)
    defer ticker.Stop()
    for {
        select {
        case <-ctx.Done():
            return
        case <-ticker.C:
            c.ChanSeries <- series[0]
        }
    }
}
```

## Client API

### Config

```go
c := datadog.NewClient(&datadog.Config{
    Host:          "hostname",               // Used in the host tags and logs URLs; series carry their own Host
    HostTags:      []string{"os:linux"},     // Optional: sent by Run after its first successful flush, then hourly (needs the APP key)
    DatadogAPIKey: "api-key",                // Required: Datadog API key
    DatadogAPPKey: "app-key",                // Required for HostTags and UpdateHostTags
    SendInterval:  time.Second * 60,         // Batch send interval, >= 5s; lower values (or 0) become 60s
    ChanSize:      1024,                     // Buffer size for ChanSeries (0 = unbuffered); the monitoring binary uses 1024
    ClientMetrics: &datadog.ClientMetrics{}, // Optional: created when nil
})
```

`NewClient` writes the effective `SendInterval` back into the `Config`. The `Logger` field is unused.

### Methods

| Method | Description |
|--------|-------------|
| `Run(ctx)` | Background loop: reads from `ChanSeries`, aggregates, sends every `SendInterval`. Sends `HostTags` in a goroutine after the first successful flush, then hourly; failures are retried with backoff, and `400`/`401`/`403`/`413` stop the updates. Flushes pending series, including the ones buffered in `ChanSeries`, on context cancellation (5s timeout). Run in a goroutine. |
| `SendSeries(ctx, []Series)` | Synchronous send. Compresses with zlib and POSTs to Datadog API. |
| `SendLogs(ctx, *bytes.Buffer)` | Send logs to the Datadog Logs API v2. The buffer must be a zlib-compressed JSON array of at most 1000 logs, under 5MB uncompressed (the [log forwarder](#forwarding-logs) builds it). |
| `UpdateHostTags(ctx, []string)` | Replace the host tags of `Host` in Datadog (requires APP key). Plain JSON, no compression. |
| `MetricClientUp(host, tags...)` | Send a `client.up` gauge (value 1) via the channel. Blocks until `Run` reads it. |
| `MetricClientShutdown(ctx, host, tags...)` | Send a `client.shutdown` gauge synchronously. |

### Client Statistics

The client always tracks these statistics in `c.Stats` (the `ClientMetrics` from the config, or one created by `NewClient`). Take its embedded `RWMutex` read lock to read them:

| Field | Description |
|-------|-------------|
| `SentSeriesBytes` | Compressed bytes sent |
| `SentSeries` | Number of series sent |
| `SentSeriesErrors` | Failed periodic flushes in `Run` |
| `StoreAggregations` | Series merged during aggregation |
| `SentLogsBytes` | Log bytes sent |
| `SentLogsErrors` | Log send failures |

## Using Measures

`Measures` provides a higher-level API on top of the channel, handling deduplication and delta computation. See [Metrics System](metrics-system.md) for full details. A `Measures` is not goroutine-safe: create one per goroutine.

```go
m := metrics.NewMeasures(c.ChanSeries)

// Gauge - send immediately
m.Gauge(&metrics.Sample{
    Name:  "my.gauge",
    Value: 42,
    Time:  time.Now(),
    Host:  "my-host",
    Tags:  []string{"env:prod"},
})

// GaugeDeviation - only send if value changed or maxAge elapsed
m.GaugeDeviation(&metrics.Sample{
    Name:  "my.temperature",
    Value: 22.5,
    Time:  time.Now(),
    Host:  "my-host",
    Tags:  []string{"sensor:cpu"},
}, time.Minute*5)

// Count - compute delta between consecutive samples
m.Count(&metrics.Sample{
    Name:  "my.counter",
    Value: 1000, // absolute value; delta computed from previous call
    Time:  time.Now(),
    Host:  "my-host",
})
```

| Method | Use When |
|--------|----------|
| `Gauge` | Every reading matters |
| `GaugeDeviation` | Value may be stable; skip unchanged values |
| `Count` | Monotonically increasing counter (computes delta) |
| `CountWithNegativeReset` | Counter that can reset to zero |
| `Incr` / `IncrWithInterval` | Value already is a delta per collection |

## Using the Tagger

The tagger provides optional dynamic tag management:

```go
import "github.com/JulienBalestra/monitoring/pkg/tagger"

t := tagger.NewTagger()

// Store tags for an entity
tag, _ := tagger.NewTag("role", "web")
t.Update("my-host", tag)

// Retrieve tags
tags := t.GetUnstable("my-host") // ["role:web"]

// Use with metrics
m.Gauge(&metrics.Sample{
    Name:  "my.metric",
    Value: 1,
    Time:  time.Now(),
    Host:  "my-host",
    Tags:  append(tags, "extra:tag"),
})
```

The tagger keeps every entity until it is purged. When entities come and go, like the devices of a network, call `Purge` periodically: it removes the entities neither written nor read for at least the given age, never earlier. It sweeps at most every quarter of that age and does nothing in between, so it is cheap to call often.

```go
// every hour: removes the entities idle for 12h, at the latest after about 16h
t.Purge(tagger.DefaultMaxAge)
```

## Forwarding Logs

`forward.NewDatadogForwarder` returns a zap sink that sends the logs to the Datadog Logs API through the client (any `forward.LogsSender` works):

```go
import (
    "time"

    "github.com/JulienBalestra/monitoring/pkg/datadog/forward"
    "go.uber.org/zap"
    "go.uber.org/zap/zapcore"
)

// once per process: zap sinks are registered globally
err := zap.RegisterSink(forward.DatadogZapScheme, forward.NewDatadogForwarder(context.Background(), c))
if err != nil {
    panic(err)
}
zc := zap.NewProductionConfig()
zc.OutputPaths = append(zc.OutputPaths, forward.DatadogZapOutput) // "datadog://zap"
// keys Datadog reads without a pipeline: the date in epoch milliseconds, the body, and zap's "level"
zc.EncoderConfig.TimeKey = "timestamp"
zc.EncoderConfig.EncodeTime = func(t time.Time, enc zapcore.PrimitiveArrayEncoder) { enc.AppendInt64(t.UnixMilli()) }
zc.EncoderConfig.MessageKey = "message"
logger, err := zc.Build()
if err != nil {
    panic(err)
}
logger = logger.With(zap.String("host", "my-host")) // the intake reads the host of each log from it
defer logger.Sync() // sends the logs still buffered
logger.Info("hello from my program")
```

The sink buffers the log lines and sends them in a background goroutine every minute, or as soon as 1MB is buffered, as JSON arrays of at most 1000 logs per request. Use the JSON encoder: a line that isn't a valid JSON object is sent as the `message` of one, and dropped if that doesn't fit in a request. After a failed send, it only retries the unsent logs, on the next minute. When Datadog can't be reached, the buffer keeps up to the newest 4MB and drops the oldest lines beyond that, 512KB at a time. The logs of a request failing with an error whose `Permanent() bool` method returns true, like the client's errors for a `400`, `401`, `403` or `413`, are dropped instead of being retried; the next requests wait for the next minute. `Sync()` waits for an in-flight send, then sends what is left, within 45s in total; each request is also bounded by the client's 15s timeout. Cancelling the context stops the background sending, and `Sync()` still works afterwards.

## Design Notes

- **Channel-based**: Metrics are submitted via `ChanSeries`. Multiple goroutines can write safely; with the default unbuffered channel, each write blocks until `Run()` reads it.
- **Aggregation**: The `Run()` loop merges series with the same metric name, host, type, interval, and tags before sending. There is one request per `SendInterval`; aggregation keeps its payload small.
- **Graceful shutdown**: Cancel the context passed to `Run()`. It flushes pending series with a 5-second timeout before returning.
- **Compression**: Series and logs payloads are zlib-compressed at the default level: on a typical series payload, it is about 3.5 times cheaper than the best compression, for a payload about 12% bigger (2.5% of the JSON size instead of 2.2%). Host tags are plain JSON.
- **Send interval**: Must be >= 5 seconds. If set below this, defaults to 60 seconds.
- **Datadog site**: The endpoints are hard-coded to the US1 site (`datadoghq.com`). TLS certificates are verified, with embedded fallback roots for systems without any. The API key is sent in the `DD-API-KEY` header, never in a URL.
- **Closing `ChanSeries`**: `Run()` flushes the pending series and returns, like on cancellation.
