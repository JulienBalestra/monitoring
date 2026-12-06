package exporter

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/datadog"
	"github.com/JulienBalestra/monitoring/pkg/tagger"

	"github.com/matttproud/golang_protobuf_extensions/v2/pbutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func newTestCollector(client *http.Client) *Collector {
	return &Collector{
		client: client,
		metricsMap: map[string][]func(*dto.MetricFamily){
			SourceGoRoutinesMetrics: {buildRenameFunction(DestinationGoroutinesMetrics)},
		},
		wantedMetrics: 1,
	}
}

func assertGoroutines(t *testing.T, families map[string]*dto.MetricFamily) {
	t.Helper()
	require.Len(t, families, 1)
	mf, ok := families[SourceGoRoutinesMetrics]
	require.True(t, ok)
	assert.Equal(t, DestinationGoroutinesMetrics, mf.GetName())
	require.Len(t, mf.GetMetric(), 1)
	assert.Equal(t, 7.0, mf.GetMetric()[0].GetGauge().GetValue())
}

func TestGetMetricsFamilyText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprint(w, "# TYPE go_goroutines gauge\n"+
			"go_goroutines 7\n"+
			"# TYPE unwanted_metric counter\n"+
			"unwanted_metric{label=\"value\"} 1\n")
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	require.NoError(t, err)
	families, err := newTestCollector(srv.Client()).getMetricsFamily(req)
	require.NoError(t, err)
	assertGoroutines(t, families)
}

func TestGetMetricsFamilyProtobuf(t *testing.T) {
	families := []*dto.MetricFamily{
		{
			Name:   proto.String("unwanted_metric"),
			Type:   dto.MetricType_COUNTER.Enum(),
			Metric: []*dto.Metric{{Counter: &dto.Counter{Value: proto.Float64(1)}}},
		},
		{
			Name:   proto.String(SourceGoRoutinesMetrics),
			Type:   dto.MetricType_GAUGE.Enum(),
			Metric: []*dto.Metric{{Gauge: &dto.Gauge{Value: proto.Float64(7)}}},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", appProtobuf+"; proto="+protoMF+"; encoding=delimited")
		for _, mf := range families {
			if _, err := pbutil.WriteDelimited(w, mf); err != nil {
				t.Errorf("failed to write metric family: %v", err)
				return
			}
		}
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	require.NoError(t, err)
	got, err := newTestCollector(srv.Client()).getMetricsFamily(req)
	require.NoError(t, err)
	assertGoroutines(t, got)
}

func TestNewDefaultPrometheusExporter(t *testing.T) {
	conf := &collector.Config{
		MetricsClient: datadog.NewClient(&datadog.Config{}),
		Tagger:        tagger.NewTagger(),
		Options:       map[string]string{OptionURL: "http://127.0.0.1:9090/metrics"},
	}
	c := NewDefaultPrometheusExporter(conf).(*Collector)
	assert.Equal(t, time.Second*30, conf.CollectInterval)
	assert.Equal(t, time.Second*30, c.client.Timeout)
	assert.Equal(t, []string{"collector:" + CollectorName}, conf.Tags)
	assert.Equal(t, DestinationGoroutinesMetrics, conf.Options[SourceGoRoutinesMetrics])
	assert.Equal(t, DestinationGoMemstatsHeapMetrics, conf.Options[SourceGoMemstatsHeapMetrics])
	assert.Equal(t, 2, c.wantedMetrics)
}
