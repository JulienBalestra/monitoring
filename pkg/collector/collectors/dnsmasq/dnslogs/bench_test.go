package dnslogs

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/datadog"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
)

func BenchmarkProcessLine(b *testing.B) {
	content, err := os.ReadFile("fixtures/dnsmasq.log")
	if err != nil {
		b.Fatal(err)
	}
	lines := bytes.SplitAfter(content, []byte{'\n'})
	c := newLog(&collector.Config{
		Host:            "entity",
		Tagger:          tagger.NewTagger(),
		CollectInterval: time.Second,
		MetricsClient:   datadog.NewClient(&datadog.Config{}),
	})
	dt, err := time.Parse(dnsmasqDateFormat, "2020Apr 20 20:30:11")
	if err != nil {
		b.Fatal(err)
	}
	c.startTailing = dt
	queries := make(map[string]*dnsQuery)
	b.ReportAllocs()
	for b.Loop() {
		for _, line := range lines {
			c.processLine(queries, line)
		}
	}
}
