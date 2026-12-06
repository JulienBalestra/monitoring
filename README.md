# monitoring

A lightweight Go daemon that runs pluggable collectors and sends their metrics and logs straight to the Datadog API, with no Datadog Agent. It is built for small Linux hosts: DD-WRT routers (arm), Raspberry Pi (arm64) and servers (amd64).

Collectors cover the system (load, memory, uptime), the network (ARP, conntrack, interfaces, wireless, ping), dnsmasq (DHCP, DNS queries), WireGuard, devices (Shelly, Freebox, Google Home) and Prometheus endpoints (CoreDNS, etcd). See [all collectors](docs/collectors.md).

## Getting started

```bash
make build   # native build to bin/monitoring; make arm|arm64|amd64 cross-compile for Linux

cat > config.local.yaml <<EOF
collectors:
  - name: load
  - name: memory
  - name: golang
EOF

export DATADOG_API_KEY=<your-api-key>
./bin/monitoring --config-file=config.local.yaml --log-output=stdout
```

Only the listed collectors run. [`config.yaml`](config.yaml) lists every collector with its defaults, and [`setups/`](setups) holds ready-made configs for DD-WRT and Raspberry Pi. `load` and `memory` are Linux-only, and `./bin/monitoring --help` lists the flags.

## Embed it in a Go application

Import the `datadog` and `metrics` packages to send metrics and logs from any Go program, again with no Agent:

```go
c := datadog.NewClient(&datadog.Config{
	Host:          "my-host",
	DatadogAPIKey: os.Getenv("DATADOG_API_KEY"),
})
go c.Run(ctx) // aggregates the series and sends them every 60s

m := metrics.NewMeasures(c.ChanSeries)
m.Gauge(&metrics.Sample{Name: "app.queue.size", Value: 42, Time: time.Now(), Host: "my-host"})

// forward the zap logs: add forward.DatadogZapOutput to the zap config OutputPaths
_ = zap.RegisterSink(forward.DatadogZapScheme, forward.NewDatadogForwarder(ctx, c))
```

Data goes to the Datadog US1 site (`datadoghq.com`). See the [example](pkg/datadog/example/example.go) and [library usage](docs/library-usage.md).

## Documentation

[Architecture](docs/architecture.md) · [Configuration](docs/configuration.md) · [Collectors](docs/collectors.md) · [Deployment](docs/deployment.md) · [Library usage](docs/library-usage.md) · [Adding a collector](docs/adding-a-collector.md) · [Metrics system](docs/metrics-system.md)
