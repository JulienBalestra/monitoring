package dnslogs

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/datadog"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogCollect(t *testing.T) {
	b, err := os.ReadFile("fixtures/dnsmasq.log")
	require.NoError(t, err)
	queries := make(map[string]*dnsQuery)

	c := newLog(&collector.Config{
		Host:            "entity",
		Tagger:          tagger.NewTagger(),
		CollectInterval: time.Second,
		MetricsClient: datadog.NewClient(&datadog.Config{
			ChanSize: 1000,
		}),
	})
	c.ignoreDomains = make(map[string]struct{})
	c.now = func() time.Time { return time.Date(2020, time.April, 21, 0, 0, 0, 0, time.UTC) }

	c.conf.Tagger.Add("192.168.1.1", tagger.NewTagUnsafe("lease", "host-a"))
	c.conf.Tagger.Add("192.168.1.114", tagger.NewTagUnsafe("lease", "host-b"))
	dt, err := time.Parse(dnsmasqDateFormat, "2020Apr 20 20:30:11")
	require.NoError(t, err)
	c.startTailing = dt

	lines := bytes.Split(b, []byte{'\n'})
	for _, line := range lines {
		c.processLine(queries, line)
	}
	assert.Len(t, queries, 8)
	assert.Equal(t, 5., queries[key("A", "datadoghq.com", "192.168.1.1")].count)
	assert.Equal(t, 1., queries[key("AAAA", "datadoghq.com", "192.168.1.1")].count)
	assert.Equal(t, 1., queries[key("A", "datadoghq.com", "192.168.1.114")].count)
	assert.Equal(t, 1., queries[key("TXT", "hits.bind", "127.0.0.1")].count)
	assert.Equal(t, 1., queries[key("TXT", "misses.bind", "127.0.0.1")].count)
	assert.Equal(t, 1., queries[key("TXT", "evictions.bind", "127.0.0.1")].count)
	assert.Equal(t, 1., queries[key("TXT", "cachesize.bind", "127.0.0.1")].count)
	assert.Equal(t, 1., queries[key("A", "a.b", "1.1.1.1")].count)
	for _, query := range queries {
		require.NoError(t, c.measures.Count(c.queryToSample(time.Now(), c.Tags(), query)), query)
		assert.Len(t, c.conf.MetricsClient.ChanSeries, 0)
		for i := 0; i < len(c.conf.MetricsClient.ChanSeries); i++ {
			t.Errorf("incorrect number of elt in the SeriesCh: %v", <-c.conf.MetricsClient.ChanSeries)
		}
	}
	for _, line := range lines {
		c.processLine(queries, line)
	}

	dt, err = time.Parse(dnsmasqDateFormat, "2020Apr 20 21:30:11")
	require.NoError(t, err)
	c.startTailing = dt
	c.caughtUp = false

	queries = make(map[string]*dnsQuery)
	for _, line := range lines {
		c.processLine(queries, line)
	}

	require.NoError(t, err)
	assert.Equal(t, 3., queries[key("A", "datadoghq.com", "192.168.1.1")].count)
	assert.Equal(t, 1., queries[key("AAAA", "datadoghq.com", "192.168.1.1")].count)
	assert.Equal(t, 1., queries[key("A", "datadoghq.com", "192.168.1.114")].count)
	assert.Equal(t, 1., queries[key("TXT", "hits.bind", "127.0.0.1")].count)
	assert.Equal(t, 1., queries[key("TXT", "misses.bind", "127.0.0.1")].count)
	assert.Equal(t, 1., queries[key("TXT", "evictions.bind", "127.0.0.1")].count)
	assert.Equal(t, 1., queries[key("TXT", "cachesize.bind", "127.0.0.1")].count)
}

func key(queryType, domain, ipAddress string) string {
	return string(appendQueryKey(nil, []byte(queryType), []byte(domain), []byte(ipAddress)))
}
