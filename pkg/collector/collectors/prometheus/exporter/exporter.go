package exporter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/matttproud/golang_protobuf_extensions/v2/pbutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"go.uber.org/zap"
)

const (
	CollectorName = "prometheus"

	OptionURL = "exporter-url"

	appProtobuf  = "application/vnd.google.protobuf"
	protoMF      = "io.prometheus.client.MetricFamily"
	acceptHeader = appProtobuf + ";" +
		"proto=" + protoMF + ";" +
		"encoding=delimited;" +
		"q=0.7,text/plain;" +
		"version=0.0.4;" +
		"q=0.3"

	SourceGoRoutinesMetrics      = "go_goroutines"
	DestinationGoroutinesMetrics = "golang.runtime.goroutines"

	SourceGoMemstatsHeapMetrics      = "go_memstats_heap_alloc_bytes"
	DestinationGoMemstatsHeapMetrics = "golang.heap.alloc"
)

type Collector struct {
	conf     *collector.Config
	measures *metrics.Measures

	client        *http.Client
	metricsMap    map[string][]func(*dto.MetricFamily)
	wantedMetrics int
}

func buildRenameFunction(n string) func(family *dto.MetricFamily) {
	return func(family *dto.MetricFamily) {
		family.Name = &n
	}
}

// NewDefaultPrometheusExporter applies the prometheus collector defaults, then builds it.
// Collectors wrapping the exporter (coredns, etcd...) apply their own defaults and call NewPrometheusExporter.
func NewDefaultPrometheusExporter(conf *collector.Config) collector.Collector {
	collector.WithDefaults(&Collector{conf: conf})
	return NewPrometheusExporter(conf)
}

func NewPrometheusExporter(conf *collector.Config) collector.Collector {
	m := make(map[string][]func(*dto.MetricFamily))
	for k, v := range conf.Options {
		if k == OptionURL {
			continue
		}
		if v == "" {
			m[k] = make([]func(family *dto.MetricFamily), 0)
			continue
		}
		m[k] = []func(family *dto.MetricFamily){buildRenameFunction(v)}
	}
	return &Collector{
		conf:          conf,
		measures:      metrics.NewMeasures(conf.MetricsClient.ChanSeries),
		metricsMap:    m,
		wantedMetrics: len(m),
		client:        &http.Client{Timeout: conf.CollectInterval},
	}
}

func (c *Collector) SubmittedSeries() float64 {
	return c.measures.GetTotalSubmittedSeries()
}

func (c *Collector) AddMappingFunction(metricSourceName string, f func(*dto.MetricFamily)) {
	c.metricsMap[metricSourceName] = append(c.metricsMap[metricSourceName], f)
}

func (c *Collector) DefaultTags() []string {
	return []string{
		"collector:" + CollectorName,
	}
}

func (c *Collector) Tags() []string {
	return collector.HostTags(c.conf)
}

func (c *Collector) DefaultOptions() map[string]string {
	return map[string]string{
		SourceGoMemstatsHeapMetrics: DestinationGoMemstatsHeapMetrics,
		SourceGoRoutinesMetrics:     DestinationGoroutinesMetrics,
	}
}

func (c *Collector) DefaultCollectInterval() time.Duration {
	return time.Second * 30
}

func (c *Collector) Config() *collector.Config {
	return c.conf
}

func (c *Collector) IsDaemon() bool { return false }

func (c *Collector) Name() string {
	return CollectorName
}

func (c *Collector) getMetricsFamily(req *http.Request) (map[string]*dto.MetricFamily, error) {
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request for URL failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("request for URL %s returned HTTP status %s", req.URL.String(), resp.Status)
	}
	mediaType, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	families := make(map[string]*dto.MetricFamily, c.wantedMetrics)
	if mediaType == appProtobuf && params["encoding"] == "delimited" && params["proto"] == protoMF {
		for {
			mf := &dto.MetricFamily{}
			_, err = pbutil.ReadDelimited(resp.Body, mf)
			if err != nil {
				if err == io.EOF {
					break
				}
				return families, fmt.Errorf("reading metric family protocol buffer failed: %v", err)
			}
			functions, ok := c.metricsMap[mf.GetName()]
			if !ok {
				continue
			}
			families[mf.GetName()] = mf
			for _, f := range functions {
				f(mf)
			}
			if len(families) == c.wantedMetrics {
				return families, nil
			}
		}
		for k := range c.metricsMap {
			_, ok := families[k]
			if !ok {
				zap.L().Debug("missing metric", zap.String("name", k))
			}
		}
		return families, nil
	}
	// The zero value of expfmt.TextParser is invalid and panics on the first
	// metric name it validates; it must be built with NewTextParser.
	parser := expfmt.NewTextParser(model.UTF8Validation)
	metricFamilies, err := parser.TextToMetricFamilies(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading text format failed: %v", err)
	}
	for name, functions := range c.metricsMap {
		mf, ok := metricFamilies[name]
		if !ok {
			zap.L().Debug("missing metric", zap.String("name", name))
			continue
		}
		families[mf.GetName()] = mf
		for _, f := range functions {
			f(mf)
		}
	}
	return families, nil
}

func (c *Collector) getTagsFromLabels(tags []string, labels []*dto.LabelPair) []string {
	for _, elt := range labels {
		if elt.GetValue() == "" {
			continue
		}
		if elt.GetName() == "" {
			continue
		}
		tags = append(tags, elt.GetName()+":"+elt.GetValue())
	}
	// the quantile: and le: tags are appended to the result in a loop, they must not share a backing array
	return slices.Clip(tags)
}

func (c *Collector) Collect(ctx context.Context) error {
	u, ok := c.conf.Options[OptionURL]
	if !ok {
		zap.L().Error("missing option", zap.String("options", OptionURL))
		return errors.New("missing option " + OptionURL)
	}
	ctx, cancel := context.WithTimeout(ctx, c.conf.CollectInterval)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Add("Accept", acceptHeader)
	now := time.Now()
	families, err := c.getMetricsFamily(req)
	if err != nil {
		return err
	}
	tags := c.Tags()
	// the getters of the protocol buffers are nil safe: a malformed exporter doesn't panic the collector
	for _, mf := range families {
		name := mf.GetName()
		switch mf.GetType() {
		case dto.MetricType_COUNTER:
			for _, m := range mf.Metric {
				if m.GetCounter() == nil || m.GetCounter().Value == nil {
					continue
				}
				_ = c.measures.CountWithNegativeReset(&metrics.Sample{
					Name:  name,
					Value: m.GetCounter().GetValue(),
					Time:  now,
					Host:  c.conf.Host,
					Tags:  c.getTagsFromLabels(tags, m.Label),
				})
			}
		case dto.MetricType_GAUGE:
			for _, m := range mf.Metric {
				if m.GetGauge() == nil || m.GetGauge().Value == nil {
					continue
				}
				c.measures.GaugeDeviation(&metrics.Sample{
					Name:  name,
					Value: m.GetGauge().GetValue(),
					Time:  now,
					Host:  c.conf.Host,
					Tags:  c.getTagsFromLabels(tags, m.Label),
				}, c.conf.CollectInterval*2)
			}

		case dto.MetricType_SUMMARY:
			for _, m := range mf.Metric {
				if m.GetSummary() == nil || m.GetSummary().SampleCount == nil || m.GetSummary().SampleSum == nil {
					continue
				}
				count, sum := float64(m.GetSummary().GetSampleCount()), m.GetSummary().GetSampleSum()
				labelsAsTags := c.getTagsFromLabels(tags, m.Label)
				_ = c.measures.CountWithNegativeReset(&metrics.Sample{
					Name:  name + ".count",
					Value: count,
					Time:  now,
					Host:  c.conf.Host,
					Tags:  labelsAsTags,
				})
				c.measures.GaugeDeviation(&metrics.Sample{
					Name:  name + ".sum",
					Value: sum,
					Time:  now,
					Host:  c.conf.Host,
					Tags:  labelsAsTags,
				}, c.conf.CollectInterval*2)
				for _, q := range m.Summary.Quantile {
					c.measures.GaugeDeviation(&metrics.Sample{
						Name:  name,
						Value: q.GetValue(),
						Time:  now,
						Host:  c.conf.Host,
						Tags:  append(labelsAsTags, "quantile:"+strconv.FormatFloat(q.GetQuantile(), 'g', -1, 64)),
					}, c.conf.CollectInterval*2)
				}
				if count == 0 || sum == 0 {
					continue
				}
				// avoid NaN value
				c.measures.GaugeDeviation(&metrics.Sample{
					Name:  name + ".avg",
					Value: sum / count,
					Time:  now,
					Host:  c.conf.Host,
					Tags:  labelsAsTags,
				}, c.conf.CollectInterval*2)
			}

		case dto.MetricType_HISTOGRAM:
			for _, m := range mf.Metric {
				if m.GetHistogram() == nil || m.GetHistogram().SampleCount == nil || m.GetHistogram().SampleSum == nil {
					continue
				}
				count, sum := float64(m.GetHistogram().GetSampleCount()), m.GetHistogram().GetSampleSum()
				labelsAsTags := c.getTagsFromLabels(tags, m.Label)
				_ = c.measures.CountWithNegativeReset(&metrics.Sample{
					Name:  name + ".count",
					Value: count,
					Time:  now,
					Host:  c.conf.Host,
					Tags:  labelsAsTags,
				})
				c.measures.GaugeDeviation(&metrics.Sample{
					Name:  name + ".sum",
					Value: sum,
					Time:  now,
					Host:  c.conf.Host,
					Tags:  labelsAsTags,
				}, c.conf.CollectInterval*2)
				for _, b := range m.Histogram.Bucket {
					c.measures.GaugeDeviation(&metrics.Sample{
						Name:  name,
						Value: float64(b.GetCumulativeCount()),
						Time:  now,
						Host:  c.conf.Host,
						Tags:  append(labelsAsTags, "le:"+strconv.FormatFloat(b.GetUpperBound(), 'g', -1, 64)),
					}, c.conf.CollectInterval*2)
				}
				if count == 0 || sum == 0 {
					continue
				}
				// avoid NaN value
				c.measures.GaugeDeviation(&metrics.Sample{
					Name:  name + ".avg",
					Value: sum / count,
					Time:  now,
					Host:  c.conf.Host,
					Tags:  labelsAsTags,
				}, c.conf.CollectInterval*2)
			}
		}
	}
	// label values can change, like the gRPC methods: forget the series not seen for a while
	c.measures.Purge()
	return nil
}
