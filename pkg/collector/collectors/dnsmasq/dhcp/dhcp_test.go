package dhcp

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
	leases := filepath.Join(t.TempDir(), "dnsmasq.leases")
	require.NoError(t, os.WriteFile(leases, []byte(`1586873170 B8:27:EB:8f:78:ea 192.168.1.149 raspberrypi 01:b8:27:eb:8f:78:ea
1586868169 b0:2a:43:1e:62:99 192.168.1.134 * *
duid 00:01:00:01:26:4a:7e:5b:b8:27:eb:8f:78:ea
1586873170 1234567 fd00::149 raspberrypi 00:01:00:01:26:4a:7e:5b:b8:27:eb:8f:78:ea
`), 0644))

	client := datadog.NewClient(&datadog.Config{ChanSize: 10})
	tags := tagger.NewTagger()
	c := NewDNSMasqDHCP(&collector.Config{
		MetricsClient:   client,
		Tagger:          tags,
		Host:            "router",
		CollectInterval: time.Second,
		Options:         map[string]string{optionDNSMasqLeaseFile: leases},
	})
	// the DHCPv6 lease has an IAID instead of a mac address
	require.NotPanics(t, func() { require.NoError(t, c.Collect(t.Context())) })
	require.Len(t, client.ChanSeries, 3)

	s := <-client.ChanSeries
	assert.Contains(t, s.Tags, "mac:b8-27-eb-8f-78-ea")
	assert.Contains(t, s.Tags, "vendor:raspberry-pi-foundation")
	assert.Contains(t, s.Tags, "lease:raspberrypi")
	assert.Contains(t, tags.Get("192.168.1.149"), "lease:raspberrypi")

	s = <-client.ChanSeries
	assert.Contains(t, s.Tags, "lease:wildcard")

	s = <-client.ChanSeries
	assert.Contains(t, s.Tags, "vendor:unknown")
}
