package http_collector

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/datadog"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectTags(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	port := srv.URL[strings.LastIndexByte(srv.URL, ':')+1:]

	client := datadog.NewClient(&datadog.Config{ChanSize: 10})
	c := NewHTTP(&collector.Config{
		MetricsClient:   client,
		Tagger:          tagger.NewTagger(),
		Host:            "router",
		CollectInterval: time.Second,
		Options:         map[string]string{OptionURL: srv.URL + "/health"},
	})
	require.NoError(t, c.Collect(t.Context()))
	require.Len(t, client.ChanSeries, 1)
	s := <-client.ChanSeries
	assert.Equal(t, "latency.http", s.Metric)
	for _, tag := range []string{
		"code:418",
		"ip:127.0.0.1",
		"port:" + port,
		"path:/health",
		"scheme:http",
		"method:GET",
	} {
		assert.Contains(t, s.Tags, tag)
	}
}
