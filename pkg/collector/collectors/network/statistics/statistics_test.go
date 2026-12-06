package statistics

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/datadog"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeStatistic(t *testing.T, dir, device, name, content string) {
	t.Helper()
	p := filepath.Join(dir, device, "statistics")
	require.NoError(t, os.MkdirAll(p, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(p, name), []byte(content), 0644))
}

func TestCollect(t *testing.T) {
	dir := t.TempDir()
	writeStatistic(t, dir, "eth0", "rx_bytes", "100\n")
	// an empty read must not crash the collector
	writeStatistic(t, dir, "eth0", "tx_bytes", "")

	client := datadog.NewClient(&datadog.Config{ChanSize: 10})
	c := NewStatistics(&collector.Config{
		MetricsClient:   client,
		Tagger:          tagger.NewTagger(),
		Host:            "router",
		CollectInterval: time.Second,
		Options:         map[string]string{optionSysClassPath: dir + "/"},
	})
	require.NoError(t, c.Collect(t.Context()))
	assert.Len(t, client.ChanSeries, 0, "the first collection stores the counters")

	time.Sleep(1100 * time.Millisecond)
	writeStatistic(t, dir, "eth0", "rx_bytes", "250\n")
	require.NoError(t, c.Collect(t.Context()))
	require.Len(t, client.ChanSeries, 1)
	s := <-client.ChanSeries
	assert.Equal(t, "network.statistics.rx_bytes", s.Metric)
	assert.Equal(t, 150., s.Points[0][1])
	assert.Contains(t, s.Tags, "device:eth0")
	assert.Contains(t, s.Tags, "collector:"+CollectorName)
}
