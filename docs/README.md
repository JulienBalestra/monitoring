# Monitoring Documentation

A lightweight Go monitoring daemon with a plugin-based collector architecture. It periodically collects system, network, and IoT metrics from various sources and sends them, with its own logs, to the Datadog API without a Datadog Agent. It targets Linux (DD-WRT routers, Raspberry Pi, servers) and also builds on macOS for development.

## Documentation

- [Architecture](architecture.md) - System design, data flow, startup sequence, and package map
- [Configuration](configuration.md) - CLI flags, YAML config file format, and environment variables
- [Metrics System](metrics-system.md) - Metrics pipeline internals: types, aggregation, and wire protocol
- [Collectors](collectors.md) - Reference for all collectors: metrics, options, tags, and modes
- [Adding a Collector](adding-a-collector.md) - Step-by-step guide for implementing a new collector
- [Library Usage](library-usage.md) - Using the datadog, metrics, and tagger packages as an imported Go library
- [Deployment](deployment.md) - Build targets, CI, DD-WRT router, Raspberry Pi, development setup, and logging

Ready-made configurations live in [`setups/`](../setups), and the DD-WRT router setup is described in [its README](../setups/dd-wrt/router/README.md).
