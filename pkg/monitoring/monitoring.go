package monitoring

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/JulienBalestra/dry/pkg/version"
	"github.com/JulienBalestra/dry/pkg/zapconfig"
	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/collector/catalog"
	"github.com/JulienBalestra/monitoring/pkg/datadog"
	"github.com/JulienBalestra/monitoring/pkg/datadog/forward"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// DefaultChanSize buffers the series sent by the collectors to the Datadog client:
// unbuffered, each series is a goroutine handoff, and the collectors block while the client sends a payload.
const DefaultChanSize = 1024

// taggerPurgeInterval is the period of the tagger purges: with tagger.DefaultMaxAge, the tagger sweeps every 3h,
// and an entity is removed once idle for 12h, at the latest after about 16h.
const taggerPurgeInterval = time.Hour

func NewDefaultConfig() *Config {
	return &Config{
		DatadogClientConfig: &datadog.Config{
			ClientMetrics: &datadog.ClientMetrics{},
			ChanSize:      DefaultChanSize,
		},
		ZapConfig: newZapConfig(),
	}
}

// newZapConfig returns the zap configuration of zapconfig, with keys the Datadog logs intake reads
// without a pipeline: the date in timestamp, as epoch milliseconds, the status in level and the body in message.
func newZapConfig() *zap.Config {
	c := zapconfig.NewZapConfig()
	c.EncoderConfig.TimeKey = "timestamp"
	c.EncoderConfig.EncodeTime = epochMillisTimeEncoder
	c.EncoderConfig.LevelKey = "level"
	c.EncoderConfig.EncodeLevel = levelEncoder
	c.EncoderConfig.MessageKey = "message"
	return c
}

// levelEncoder encodes the zap levels in lowercase, but dpanic and panic as critical and alert:
// Datadog reads a status starting with "d" as debug, and an unknown one, like panic, as info.
func levelEncoder(l zapcore.Level, enc zapcore.PrimitiveArrayEncoder) {
	switch l {
	case zapcore.DPanicLevel:
		enc.AppendString("critical")
	case zapcore.PanicLevel:
		enc.AppendString("alert")
	default:
		zapcore.LowercaseLevelEncoder(l, enc)
	}
}

// epochMillisTimeEncoder encodes t as integer epoch milliseconds, the epoch format of the Datadog log dates.
func epochMillisTimeEncoder(t time.Time, enc zapcore.PrimitiveArrayEncoder) {
	enc.AppendInt64(t.UnixMilli())
}

type Config struct {
	HostTags   []string
	ConfigFile string
	Hostname   string
	ZapConfig  *zap.Config
	ZapLevel   string

	DatadogClientConfig *datadog.Config
}

type Monitoring struct {
	conf *Config

	datadogClient *datadog.Client
	catalogConfig *catalog.ConfigFile

	Tagger *tagger.Tagger
}

func NewMonitoring(conf *Config) (*Monitoring, error) {
	if conf.Hostname == "" {
		return nil, fmt.Errorf("empty hostname")
	}
	if conf.DatadogClientConfig.SendInterval < datadog.MinimalSendInterval {
		return nil, fmt.Errorf("SendInterval must be greater or equal to %s", datadog.MinimalSendInterval)
	}
	hostTags := mergeTags(conf.DatadogClientConfig.HostTags, conf.HostTags)
	_, err := tagger.CreateTags(hostTags...)
	if err != nil {
		return nil, err
	}
	if len(hostTags) > 0 && conf.DatadogClientConfig.DatadogAPPKey == "" {
		return nil, fmt.Errorf("a Datadog APP key is required to send host tags")
	}

	catalogConfig, err := catalog.ParseConfigFile(conf.ConfigFile)
	if err != nil {
		return nil, err
	}

	if conf.DatadogClientConfig.Host == "" {
		conf.DatadogClientConfig.Host = conf.Hostname
	}
	conf.DatadogClientConfig.HostTags = hostTags
	datadogClient := datadog.NewClient(conf.DatadogClientConfig)
	err = conf.ZapConfig.Level.UnmarshalText([]byte(conf.ZapLevel))
	if err != nil {
		return nil, err
	}
	err = zap.RegisterSink(forward.DatadogZapScheme, forward.NewDatadogForwarder(context.Background(), datadogClient))
	if err != nil {
		return nil, err
	}
	logger, err := conf.ZapConfig.Build()
	if err != nil {
		return nil, err
	}
	// the host of the logs in Datadog, like the host tags
	logger = logger.With(zap.String("host", conf.DatadogClientConfig.Host))
	zap.ReplaceGlobals(logger)
	zap.RedirectStdLog(logger)
	return &Monitoring{
		conf:          conf,
		datadogClient: datadogClient,
		catalogConfig: catalogConfig,
		Tagger:        tagger.NewTagger(),
	}, nil
}

// mergeTags returns the tags of a, then the ones of b missing from a.
func mergeTags(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	var tags []string
	for _, t := range append(slices.Clip(a), b...) {
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		tags = append(tags, t)
	}
	return tags
}

func (m *Monitoring) Start(ctx context.Context) error {
	zap.L().With(zap.Int("pid", os.Getpid())).Info("starting monitoring")
	runCtx, runCancel := context.WithCancel(ctx)

	taggerWaitGroup := &sync.WaitGroup{}
	taggerWaitGroup.Add(1)
	go func() {
		m.purgeTagger(runCtx)
		taggerWaitGroup.Done()
	}()

	datadogClientContext, datadogClientCancel := context.WithCancel(context.TODO())
	datadogClientWaitGroup := &sync.WaitGroup{}
	datadogClientWaitGroup.Add(1)
	go func() {
		m.datadogClient.Run(datadogClientContext)
		close(m.datadogClient.ChanSeries)
		datadogClientWaitGroup.Done()
	}()

	collectorCatalog := catalog.CollectorCatalog()
	for _, c := range m.catalogConfig.Collectors {
		if _, ok := collectorCatalog[c.Name]; !ok {
			zap.L().Warn("ignoring unknown collector from the configuration file", zap.String("collector", c.Name))
		}
	}

	errorsChan := make(chan error, len(m.catalogConfig.Collectors))
	collectorWaitGroup := &sync.WaitGroup{}
	for name, newFn := range collectorCatalog {
		if runCtx.Err() != nil {
			break
		}
		{
			nb := 0
			zctx := zap.L().With(
				zap.String("collector", name),
			)
			for _, collectorToStart := range m.catalogConfig.Collectors {
				if collectorToStart.Name != name {
					continue
				}
				nb++
				config := &collector.Config{
					MetricsClient:   m.datadogClient,
					Tagger:          m.Tagger,
					Host:            m.conf.Hostname,
					CollectInterval: collectorToStart.Interval,
					Options:         collectorToStart.Options,
					Tags:            collectorToStart.Tags,
				}
				c := newFn(config)
				collectorWaitGroup.Add(1)
				go func(coll collector.Collector) {
					errorsChan <- collector.RunCollection(runCtx, coll)
					collectorWaitGroup.Done()
				}(c)
			}
			if nb == 0 {
				zctx.Debug("ignoring collector")
				continue
			}
			zctx.Info("collector started", zap.Int("instances", nb))
		}
	}
	tags := append(m.Tagger.GetUnstable(m.conf.Hostname),
		"commit:"+version.Commit[:min(8, len(version.Commit))],
	)
	m.datadogClient.MetricClientUp(m.conf.Hostname, tags...)
	var err error
	select {
	case <-runCtx.Done():
	case err = <-errorsChan:
		zap.L().With(zap.Int("pid", os.Getpid())).Error("failed to run collection", zap.Error(err))
	}
	runCancel()
	taggerWaitGroup.Wait()

	ctxShutdown, shutdownCancel := context.WithTimeout(context.Background(), time.Second*5)
	_ = m.datadogClient.MetricClientShutdown(ctxShutdown, m.conf.Hostname, tags...)
	shutdownCancel()
	collectorWaitGroup.Wait()
	close(errorsChan)
	datadogClientCancel()

	datadogClientWaitGroup.Wait()
	zap.L().Info("end of monitoring")
	return err
}

// purgeTagger removes the idle entities of the tagger every taggerPurgeInterval, until ctx is done:
// on a router, devices come and go, and each IP, MAC or DNS client would stay in memory forever.
func (m *Monitoring) purgeTagger(ctx context.Context) {
	ticker := time.NewTicker(taggerPurgeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			purged := m.Tagger.Purge(tagger.DefaultMaxAge)
			zap.L().Debug("purged the tagger", zap.Int("entities", purged), zap.Duration("maxAge", tagger.DefaultMaxAge))
		}
	}
}
