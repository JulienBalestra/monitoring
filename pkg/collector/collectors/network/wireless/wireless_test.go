package wireless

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

func TestCollect(t *testing.T) {
	dir := t.TempDir()
	wirelessFile := filepath.Join(dir, "wireless")
	require.NoError(t, os.WriteFile(wirelessFile, []byte(`Inter-| sta-|   Quality        |   Discarded packets               | Missed | WE
 face | tus | link level noise |  nwid  crypt   frag  retry   misc | beacon | 22
  eth1: 0000    5.  -256.  -84.       0      4      0   1413      0        0
  eth2: 0000

`), 0644))
	sysClassNet := filepath.Join(dir, "net") + "/"
	require.NoError(t, os.MkdirAll(sysClassNet+"eth1", 0755))
	require.NoError(t, os.WriteFile(sysClassNet+"eth1/address", []byte("AA:BB:CC:DD:EE:FF\n"), 0644))

	client := datadog.NewClient(&datadog.Config{ChanSize: 10})
	c := NewWireless(&collector.Config{
		MetricsClient:   client,
		Tagger:          tagger.NewTagger(),
		Host:            "router",
		CollectInterval: time.Second,
		Options: map[string]string{
			optionWirelessFile: wirelessFile,
			optionSysClassPath: sysClassNet,
		},
	})
	require.NoError(t, c.Collect(t.Context()))
	require.Len(t, client.ChanSeries, 1)
	s := <-client.ChanSeries
	assert.Equal(t, wirelessMetricPrefix+"noise", s.Metric)
	assert.Equal(t, -84., s.Points[0][1])
	assert.Contains(t, s.Tags, "device:eth1")
	// without the newline of the sysfs file
	assert.Contains(t, s.Tags, "mac:aa-bb-cc-dd-ee-ff")
}
