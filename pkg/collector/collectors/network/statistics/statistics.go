package statistics

import (
	"context"
	"errors"
	"os"
	"strconv"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/JulienBalestra/monitoring/pkg/smallfile"
	"go.uber.org/zap"
)

const (
	CollectorName = "network-statistics"

	optionSysClassPath = "sys-class-net-path"
)

type statisticFile struct {
	path       string
	metricName string
	deviceTag  string
}

type Collector struct {
	conf     *collector.Config
	measures *metrics.Measures

	statisticsFiles         []statisticFile
	statisticsFilesToUpdate time.Time
	// buf is reused to read the statistics files
	buf [64]byte
}

func NewStatistics(conf *collector.Config) collector.Collector {
	return collector.WithDefaults(&Collector{
		conf:     conf,
		measures: metrics.NewMeasures(conf.MetricsClient.ChanSeries),
	})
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

func (c *Collector) DefaultOptions() map[string]string {
	return map[string]string{
		optionSysClassPath: "/sys/class/net/",
	}
}

func (c *Collector) DefaultCollectInterval() time.Duration {
	return time.Second * 10
}

func (c *Collector) Config() *collector.Config {
	return c.conf
}

func (c *Collector) IsDaemon() bool { return false }

func (c *Collector) Name() string {
	return CollectorName
}

func (c *Collector) Collect(_ context.Context) error {
	statistics, err := c.getStatisticsFiles()
	if err != nil {
		return err
	}

	hostTags := c.Tags()
	now := time.Now()
	for _, statistic := range statistics {
		metric, err := smallfile.Read(statistic.path, c.buf[:])
		if err != nil {
			zap.L().Error("failed to read metrics from statistics",
				zap.String("metricPath", statistic.path), zap.Error(err))
			continue
		}

		i, err := strconv.ParseFloat(string(metric), 64)
		if err != nil {
			zap.L().Error("failed to parse metrics from statistics",
				zap.String("metricPath", statistic.path), zap.Error(err))
			continue
		}
		_ = c.measures.Count(&metrics.Sample{
			Name:  statistic.metricName,
			Value: i,
			Host:  c.conf.Host,
			Time:  now,
			Tags:  append(hostTags, statistic.deviceTag),
		})
	}
	return nil
}

func (c *Collector) getStatisticsFiles() ([]statisticFile, error) {
	now := time.Now()
	if now.Before(c.statisticsFilesToUpdate) && c.statisticsFiles != nil {
		return c.statisticsFiles, nil
	}

	devicesPath, ok := c.conf.Options[optionSysClassPath]
	if !ok {
		zap.L().Error("missing option", zap.String("options", optionSysClassPath))
		return nil, errors.New("missing option " + optionSysClassPath)
	}

	devices, err := os.ReadDir(devicesPath)
	if err != nil {
		return nil, err
	}

	// not nil: an empty result is cached too
	statisticsFiles := make([]statisticFile, 0)
	for _, device := range devices {
		deviceName := device.Name()
		statisticsPath := devicesPath + deviceName + "/statistics/"
		statistics, err := os.ReadDir(statisticsPath)
		if err != nil {
			zap.L().Error("failed to read statistics for device",
				zap.String("device", statisticsPath), zap.Error(err))
			continue
		}
		deviceTag := "device:" + deviceName
		for _, statistic := range statistics {
			fileName := statistic.Name()
			// built once per refresh, not on each collection
			statisticsFiles = append(statisticsFiles, statisticFile{
				path:       statisticsPath + fileName,
				metricName: "network.statistics." + fileName,
				deviceTag:  deviceTag,
			})
		}
	}
	// cache this for the added duration
	c.statisticsFilesToUpdate = now.Add(time.Minute * 5)
	c.statisticsFiles = statisticsFiles
	return statisticsFiles, nil
}
