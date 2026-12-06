package conntrack

import (
	"context"
	"strconv"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/collector/collectors/dnsmasq/exported"
	selfExported "github.com/JulienBalestra/monitoring/pkg/collector/collectors/network/exported"
	"github.com/JulienBalestra/monitoring/pkg/conntrack"
	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"go.uber.org/zap"
)

const (
	CollectorName = "network-conntrack"

	optionConntrackFile = "conntrack-file"

	maxAgeConntrackEntries = time.Hour
)

type Collector struct {
	conf     *collector.Config
	measures *metrics.Measures

	tagLease, tagDevice *tagger.Tag
	wellKnownPorts      [1024]string
	// submitted holds the aggregations of the last collection
	submitted map[aggregationKey]struct{}
}

func NewConntrack(conf *collector.Config) collector.Collector {
	return collector.WithDefaults(newConntrack(conf))
}

func (c *Collector) SubmittedSeries() float64 {
	return c.measures.GetTotalSubmittedSeries()
}

func (c *Collector) DefaultTags() []string {
	return []string{
		"collector:" + CollectorName,
	}
}

func (c *Collector) Tags() []string {
	return collector.HostTags(c.conf)
}

func newConntrack(conf *collector.Config) *Collector {
	return &Collector{
		conf:      conf,
		measures:  metrics.NewMeasuresWithMaxAge(conf.MetricsClient.ChanSeries, maxAgeConntrackEntries),
		tagLease:  tagger.NewTagUnsafe(exported.LeaseKey, tagger.MissingTagValue),
		tagDevice: tagger.NewTagUnsafe(selfExported.DeviceKey, tagger.MissingTagValue),
	}
}

func (c *Collector) DefaultOptions() map[string]string {
	return map[string]string{
		optionConntrackFile: "/proc/net/ip_conntrack",
	}
}

func (c *Collector) DefaultCollectInterval() time.Duration {
	return time.Second * 10
}

func (c *Collector) Config() *collector.Config {
	return c.conf
}

func (c *Collector) IsDaemon() bool { return true }

func (c *Collector) Name() string {
	return CollectorName
}

// portRange returns the tag value of a destination port: well-known ports are kept, the others are bucketed.
func (c *Collector) portRange(port int) string {
	if port < 0 {
		return strconv.Itoa(port)
	}
	if port < len(c.wellKnownPorts) {
		// cached: strconv.Itoa allocates for each port >= 100
		s := c.wellKnownPorts[port]
		if s == "" {
			s = strconv.Itoa(port)
			c.wellKnownPorts[port] = s
		}
		return s
	}
	if port <= 8191 {
		return "1024-8191"
	}
	if port < 49152 {
		return "8191-49151"
	}
	return "49152-65535"
}

// aggregationKey holds every tag of a network.conntrack.entries series derived from the records.
type aggregationKey struct {
	protocol             string
	destinationPortRange string
	sourceIP             string
	state                string
}

func (c *Collector) aggregationToSample(now time.Time, hostTags []string, aggr aggregationKey, count float64) *metrics.Sample {
	tags := append(hostTags,
		c.conf.Tagger.GetUnstableWithDefault(aggr.sourceIP,
			c.tagLease,
			c.tagDevice,
		)...)
	tags = append(tags,
		"protocol:"+aggr.protocol,
		"dport:"+aggr.destinationPortRange,
		"ip:"+aggr.sourceIP,
		"state:"+aggr.state,
	)
	return &metrics.Sample{
		Name:  "network.conntrack.entries",
		Value: count,
		Time:  now,
		Host:  c.conf.Host,
		Tags:  tags,
	}
}

func (c *Collector) Collect(ctx context.Context) error {
	aggregations := make(map[aggregationKey]float64)
	ticker := time.NewTicker(c.conf.CollectInterval)
	defer ticker.Stop()
	for {
		c.collect(aggregations)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// collect counts the conntrack records by aggregationKey, and submits the counts.
func (c *Collector) collect(aggregations map[aggregationKey]float64) {
	conntrackPath, ok := c.conf.Options[optionConntrackFile]
	if !ok {
		zap.L().Error("missing option", zap.String("options", optionConntrackFile))
		return
	}

	clear(aggregations)
	err := conntrack.ForEachRecord(conntrackPath, func(r *conntrack.Record) {
		aggregations[aggregationKey{
			protocol:             r.Protocol,
			destinationPortRange: c.portRange(r.From.Quad.DestinationPort),
			sourceIP:             r.From.Quad.Source,
			state:                r.State,
		}]++
	})
	if err != nil {
		zap.L().Error("failed to get conntrack records", zap.Error(err))
		return
	}
	now := time.Now()
	hostTags := c.Tags()
	if c.submitted == nil {
		c.submitted = make(map[aggregationKey]struct{})
	}
	for aggr := range c.submitted {
		if _, ok := aggregations[aggr]; ok {
			continue
		}
		// no more entries: submit 0 once, otherwise the last count stays the latest value
		_ = c.measures.GaugeDeviation(c.aggregationToSample(now, hostTags, aggr, 0), c.conf.CollectInterval*2)
		delete(c.submitted, aggr)
	}
	for aggr, count := range aggregations {
		c.submitted[aggr] = struct{}{}
		_ = c.measures.GaugeDeviation(c.aggregationToSample(now, hostTags, aggr, count), c.conf.CollectInterval*2)
	}
	c.measures.Purge()
}
