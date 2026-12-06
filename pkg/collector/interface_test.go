package collector

import (
	"context"
	"testing"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeCollector struct {
	conf *Config
}

func (c *fakeCollector) Config() *Config               { return c.conf }
func (c *fakeCollector) Collect(context.Context) error { return nil }
func (c *fakeCollector) Name() string                  { return "fake" }
func (c *fakeCollector) IsDaemon() bool                { return false }
func (c *fakeCollector) DefaultOptions() map[string]string {
	return map[string]string{"a": "1", "b": "2"}
}
func (c *fakeCollector) DefaultCollectInterval() time.Duration { return time.Minute }
func (c *fakeCollector) DefaultTags() []string                 { return []string{"collector:fake", "env:prod"} }
func (c *fakeCollector) Tags() []string                        { return c.conf.Tags }
func (c *fakeCollector) SubmittedSeries() float64              { return 0 }

func TestWithDefaults(t *testing.T) {
	t.Run("empty config", func(t *testing.T) {
		conf := &Config{}
		WithDefaults(&fakeCollector{conf: conf})
		assert.Equal(t, time.Minute, conf.CollectInterval)
		assert.Equal(t, map[string]string{"a": "1", "b": "2"}, conf.Options)
		assert.Equal(t, []string{"collector:fake", "env:prod"}, conf.Tags)
	})
	t.Run("user config", func(t *testing.T) {
		conf := &Config{
			CollectInterval: time.Second,
			Options:         map[string]string{"a": "user"},
			Tags:            make([]string, 0, 16),
		}
		conf.Tags = append(conf.Tags, "env:dev", "collector:fake", "user:tag")
		WithDefaults(&fakeCollector{conf: conf})
		assert.Equal(t, time.Second, conf.CollectInterval)
		assert.Equal(t, map[string]string{"a": "user", "b": "2"}, conf.Options)
		assert.Equal(t, []string{"env:dev", "collector:fake", "user:tag", "env:prod"}, conf.Tags)
		assert.Equal(t, len(conf.Tags), cap(conf.Tags))

		// appending to the tags never writes into a shared backing array
		first := append(conf.Tags, "target:1")
		second := append(conf.Tags, "target:2")
		assert.Equal(t, "target:1", first[len(first)-1])
		assert.Equal(t, "target:2", second[len(second)-1])
	})
}

func TestHostTags(t *testing.T) {
	tag := tagger.NewTagger()
	a, err := tagger.NewTag("a", "1")
	require.NoError(t, err)
	b, err := tagger.NewTag("b", "2")
	require.NoError(t, err)
	tag.Update("host", a, b)
	conf := &Config{Tagger: tag, Host: "host", Tags: []string{"collector:fake"}}

	hostTags := HostTags(conf)
	assert.ElementsMatch(t, []string{"a:1", "b:2", "collector:fake"}, hostTags)
	assert.Equal(t, len(hostTags), cap(hostTags))

	// a per-device loop: each series keeps its own device tag
	var series [][]string
	for _, device := range []string{"eth0", "eth1", "wlan0"} {
		series = append(series, append(hostTags, "device:"+device))
	}
	for i, device := range []string{"eth0", "eth1", "wlan0"} {
		assert.Equal(t, "device:"+device, series[i][len(series[i])-1])
	}
}
