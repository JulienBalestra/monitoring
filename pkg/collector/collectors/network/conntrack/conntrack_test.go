package conntrack

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/datadog"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectAggregations(t *testing.T) {
	conntrackFile := filepath.Join(t.TempDir(), "ip_conntrack")
	require.NoError(t, os.WriteFile(conntrackFile, []byte(strings.Join([]string{
		// same source and port, two states: two series
		"tcp      6 431999 ESTABLISHED src=10.0.0.1 dst=1.1.1.1 sport=40000 dport=22 packets=1 bytes=60 src=1.1.1.1 dst=10.0.0.1 sport=22 dport=40000 packets=1 bytes=60 [ASSURED] mark=0 use=2",
		"tcp      6 431999 ESTABLISHED src=10.0.0.1 dst=1.1.1.1 sport=40001 dport=22 packets=1 bytes=60 src=1.1.1.1 dst=10.0.0.1 sport=22 dport=40001 packets=1 bytes=60 [ASSURED] mark=0 use=2",
		"tcp      6 120 TIME_WAIT src=10.0.0.1 dst=1.1.1.1 sport=40002 dport=22 packets=1 bytes=60 src=1.1.1.1 dst=10.0.0.1 sport=22 dport=40002 packets=1 bytes=60 [ASSURED] mark=0 use=2",
		// "10.0.0.12"+"2" concatenates like "10.0.0.1"+"22"
		"tcp      6 431999 ESTABLISHED src=10.0.0.12 dst=1.1.1.1 sport=40003 dport=2 packets=1 bytes=60 src=1.1.1.1 dst=10.0.0.12 sport=2 dport=40003 packets=1 bytes=60 [ASSURED] mark=0 use=2",
		// ports above 1024 are bucketed
		"udp      17 30 src=10.0.0.1 dst=1.1.1.1 sport=40004 dport=50000 packets=1 bytes=60 src=1.1.1.1 dst=10.0.0.1 sport=50000 dport=40004 packets=1 bytes=60 mark=0 use=2",
		"udp      17 30 src=10.0.0.1 dst=1.1.1.1 sport=40005 dport=60000 packets=1 bytes=60 [UNREPLIED] src=1.1.1.1 dst=10.0.0.1 sport=60000 dport=40005 packets=0 bytes=0 mark=0 use=2",
		"udp      17 30 src=10.0.0.1 dst=1.1.1.1 sport=40006 dport=60001 packets=1 bytes=60 [UNREPLIED] src=1.1.1.1 dst=10.0.0.1 sport=60001 dport=40006 packets=0 bytes=0 mark=0 use=2",
		"",
	}, "\n")), 0644))

	client := datadog.NewClient(&datadog.Config{ChanSize: 100})
	c := NewConntrack(&collector.Config{
		MetricsClient:   client,
		Tagger:          tagger.NewTagger(),
		Host:            "router",
		CollectInterval: time.Second,
		Options:         map[string]string{optionConntrackFile: conntrackFile},
	}).(*Collector)

	aggregations := make(map[aggregationKey]float64)
	c.collect(aggregations)
	got := make(map[string]float64)
	for len(client.ChanSeries) > 0 {
		s := <-client.ChanSeries
		var tags []string
		for _, tag := range s.Tags {
			for _, prefix := range []string{"protocol:", "dport:", "ip:", "state:"} {
				if strings.HasPrefix(tag, prefix) {
					tags = append(tags, tag)
				}
			}
		}
		sort.Strings(tags)
		got[strings.Join(tags, ",")] = s.Points[0][1]
	}
	assert.Equal(t, map[string]float64{
		"dport:22,ip:10.0.0.1,protocol:tcp,state:ESTABLISHED":        2,
		"dport:22,ip:10.0.0.1,protocol:tcp,state:TIME_WAIT":          1,
		"dport:2,ip:10.0.0.12,protocol:tcp,state:ESTABLISHED":        1,
		"dport:49152-65535,ip:10.0.0.1,protocol:udp,state:REPLIED":   1,
		"dport:49152-65535,ip:10.0.0.1,protocol:udp,state:UNREPLIED": 2,
	}, got)

	// the entries of 10.0.0.12 are gone: its count is submitted as 0, once
	content, err := os.ReadFile(conntrackFile)
	require.NoError(t, err)
	var kept []string
	for _, line := range strings.Split(string(content), "\n") {
		if !strings.Contains(line, "src=10.0.0.12 ") {
			kept = append(kept, line)
		}
	}
	require.NoError(t, os.WriteFile(conntrackFile, []byte(strings.Join(kept, "\n")), 0644))
	for i := 0; i < 2; i++ {
		c.collect(aggregations)
		if i == 0 {
			// the unchanged counts are not sent again
			require.Len(t, client.ChanSeries, 1)
			s := <-client.ChanSeries
			assert.Contains(t, s.Tags, "ip:10.0.0.12")
			assert.Equal(t, 0., s.Points[0][1])
			continue
		}
		assert.Len(t, client.ChanSeries, 0)
	}

	// a read error doesn't stop the next collections
	c.conf.Options[optionConntrackFile] = filepath.Join(t.TempDir(), "missing")
	c.collect(aggregations)
	assert.Len(t, client.ChanSeries, 0)
}

func TestPortRange(t *testing.T) {
	c := &Collector{}
	for port, exp := range map[int]string{
		0:     "0",
		53:    "53",
		443:   "443",
		1023:  "1023",
		1024:  "1024-8191",
		8191:  "1024-8191",
		8192:  "8191-49151",
		49151: "8191-49151",
		49152: "49152-65535",
		65535: "49152-65535",
	} {
		assert.Equal(t, exp, c.portRange(port), port)
		// cached
		assert.Equal(t, exp, c.portRange(port), port)
	}
}
