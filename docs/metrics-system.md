# Metrics System

## Metric Types

The system supports two Datadog metric types:

- **`gauge`** - A point-in-time value (e.g., current memory usage, load average)
- **`count`** - A delta between two consecutive samples over an interval (e.g., bytes transferred, DNS queries)

## Core Types

### Sample

A raw measurement from a collector:

```go
type Sample struct {
    Name  string
    Value float64
    Time  time.Time
    Host  string
    Tags  []string
}
```

### Series

The Datadog API format, produced from samples:

```go
type Series struct {
    Metric   string       `json:"metric"`
    Points   [][2]float64 `json:"points"`             // [[timestamp, value], ...]
    Type     string       `json:"type,omitempty"`     // "gauge" or "count"
    Interval float64      `json:"interval,omitempty"` // seconds (count only)
    Host     string       `json:"host"`
    Tags     []string     `json:"tags,omitempty"`
}
```

## Measures

Each collector creates a `Measures` instance with `NewMeasures(ch)` (or `NewMeasuresWithMaxAge(ch, maxAge)`) to submit metrics. Measures handles deduplication, delta computation, and series submission to the channel. It is not goroutine-safe: use one instance per goroutine. Sending blocks until the Datadog client reads the channel.

### Methods

#### `Gauge(sample)`

Sends a gauge series immediately. Every call produces a series on the channel.

#### `GaugeDeviation(sample, maxAge)`

Sends a gauge only if:
- The value changed since the last submission for this sample hash, OR
- At least `maxAge` has elapsed since the last submission, measured between the times of the samples

This is the most commonly used method. It reduces series volume by skipping unchanged values.

#### `Count(sample)`

Computes the delta between the current and previous sample (by hash). Only sends if the delta is positive:
- First call stores the sample without sending (needs two data points to compute a delta).
- Zero delta: the stored sample is updated, nothing is sent.
- Negative delta: returns an error and keeps the old stored sample, so it keeps erroring until the value goes back above it.
- Interval ≤ 0 (same or older timestamp): returns an error.
- The interval is rounded to the second. A measured interval a second away from the series' last reported interval is reported as it, like 9s or 11s for a 10s collector: collections jitter, and a 9s count next to 10s ones would be a separate series in the payload. The same measured interval twice in a row is reported as measured, so a changed collect interval, or an unusual first interval, doesn't stick. Intervals below 4s are always reported as measured: a second is too large a share of them.

#### `CountWithNegativeReset(sample)`

Like `Count`, but silently resets on negative deltas instead of returning an error. Useful for counters that can reset (e.g., WireGuard transfer bytes after interface restart).

#### `Incr(sample)` / `IncrWithInterval(sample, interval)`

For values that are already a delta, not a running total. A zero value sends nothing, a negative value returns an error.
- `IncrWithInterval` sends `Value` as a count over `interval`, the window it was counted in (e.g., the DNS queries logged during a collect interval). It keeps no state for the series.
- `Incr` sends `Value` as a count over the time since the previous call of the same series, with the same jitter rule as `Count`; the first call has no interval.

#### `Purge()`

`Measures` keeps the value, time and last count interval of each series, not the whole sample: its tags are not retained between collections. The time is kept on the monotonic clock of `time.Now()`, so the intervals don't change when the wall clock jumps. The ages are measured between the times of the samples, on their own clock: the wall clock for samples without monotonic clock reading, like from `time.Unix`. `Purge` removes the counter and deviation entries at least `maxAge` (default 12 hours) older than the last sample and returns how many were removed, as `(counts, deviations float64)`. It does nothing until `maxAge` has passed since the last purge, so it is cheap to call on every collection. Long-running collectors should call it to prevent unbounded memory growth.

#### `Delete(sample)` / `GetTotalSubmittedSeries()`

`Delete` forgets the counter and deviation state of a sample. `GetTotalSubmittedSeries` returns the number of series sent so far, used by `SubmittedSeries()`.

## Sample Hashing

Samples are identified by an FNV hash of:
- Metric name
- Host
- Tags, in any order

A `0xff` byte, which never appears in UTF-8, separates the strings: `"ab"+"c"` and `"a"+"bc"` don't collide. Each tag is hashed on its own and the tag hashes are summed, so the order of the tags doesn't matter, and `Hash()` never writes to `Tags`: the slice is often shared with series the client goroutine is reading. The aggregation store hashes tags the same way.

This hash is used as the key for both counter tracking (previous values for delta computation) and deviation detection (previous values for change detection).

## Aggregation Store

The `AggregationStore` lives in the Datadog client goroutine and batches series before sending.

### Flow

1. Series arrive on `ChanSeries` from collectors
2. Points with a NaN or infinite value are dropped: JSON can't encode them, and a single one would fail every send. `Aggregate()` merges series with matching FNV hash (metric + host + type + interval + tags) by appending their points. The store keeps its own copy of each series and never writes in the sender's `Points`
3. On send-interval tick: all aggregated series are flushed via `SendSeries()`, in one request
4. On success: store is reset, keeping its memory for the next interval unless it held much more than it used, like after an outage. After the first success, a goroutine starts sending the host tags, if any, then refreshes them hourly.
5. On failure: `SentSeriesErrors` is incremented and garbage collection removes points older than 1 hour
6. On context cancellation: the series still buffered in `ChanSeries` are aggregated, then the pending series are flushed once, with a 5s timeout. Closing `ChanSeries` also ends `Run()`, after the same flush

### Garbage Collection

When a send fails, `GarbageCollect()` removes individual data points with timestamps older than 1 hour. Series with no remaining points are deleted entirely. This prevents unbounded memory growth during outages.

## Wire Protocol

Series are sent to `https://api.datadoghq.com/api/v1/series` as:

- **Method**: POST
- **Body**: JSON `{"series": [...]}` compressed with zlib (default level, one reused compressor)
- **Headers**: `Content-Type: application/json`, `Content-Encoding: deflate`
- **Authentication**: `DD-API-KEY` header, on every endpoint: a key in the URL would show in the errors of failed requests, which are logged and forwarded to Datadog

The other endpoints:

| Payload | Request |
|---------|---------|
| Logs | `POST https://http-intake.logs.datadoghq.com/api/v2/logs`, `DD-API-KEY` header, zlib-compressed JSON array of at most 1000 logs (`Content-Type: application/json`, `Content-Encoding: deflate`; the caller builds and compresses it, see `pkg/datadog/forward/`) |
| Host tags | `PUT https://api.datadoghq.com/api/v1/tags/hosts/<host>`, plain JSON, `DD-API-KEY` and `DD-APPLICATION-KEY` headers |

All endpoints are on the US1 Datadog site (`datadoghq.com`). The HTTP client times out after 15s, honors the `HTTPS_PROXY` environment variables, and verifies TLS certificates. `pkg/datadog` imports `golang.org/x/crypto/x509roots/fallback`: its embedded Mozilla roots are used only when the system has none, like on DD-WRT (about 130-200KB of binary). An error response is truncated to 4KB in the error message.

## Self-Instrumentation

### Per-Collector Meta-Metrics (every 5 minutes)

Periodic collectors only. The values are 5-minute deltas, so the first ones arrive about 10 minutes after start. The tags also include the tags the tagger holds for the hostname.

| Metric | Type | Tags | Description |
|--------|------|------|-------------|
| `collector.series` | count | `collector:<name>` | Series submitted |
| `collector.collections` | count | `collector:<name>`, `success:true/false` | Collection attempts |

### Datadog Client Lifecycle

| Metric | Type | Description |
|--------|------|-------------|
| `client.up` | gauge | Sent once on startup through the channel (value: 1), tagged `commit:<sha>` |
| `client.shutdown` | gauge | Sent synchronously on graceful shutdown (value: 1) |

### Datadog Client Stats (via datadog-client collector)

| Metric | Type | Description |
|--------|------|-------------|
| `client.sent.metrics.bytes` | count | Compressed bytes sent to Datadog |
| `client.sent.metrics.series` | count | Number of series sent |
| `client.metrics.errors` | count | Failed periodic flushes of the client's `Run` loop |
| `client.metrics.store.aggregations` | count | Series merged in aggregation store |
| `client.sent.logs.bytes` | count | Log bytes sent to Datadog |
| `client.logs.errors` | count | Log send failures |
