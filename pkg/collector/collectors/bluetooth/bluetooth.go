package bluetooth

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/JulienBalestra/dry/pkg/fnv"
	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/collector/collectors/bluetooth/exported"
	"github.com/JulienBalestra/monitoring/pkg/macvendor"
	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"github.com/godbus/dbus/v5"
	"github.com/muka/go-bluetooth/bluez/profile/adapter"
	"github.com/muka/go-bluetooth/bluez/profile/agent"
	"go.uber.org/zap"
)

const (
	CollectorName = "bluetooth"
)

type Collector struct {
	conf     *collector.Config
	measures *metrics.Measures
	replacer *strings.Replacer

	defaultTags []*tagger.Tag
}

func NewBluetooth(conf *collector.Config) collector.Collector {
	return collector.WithDefaults(&Collector{
		conf:     conf,
		measures: metrics.NewMeasures(conf.MetricsClient.ChanSeries),
		replacer: strings.NewReplacer(
			":", "-",
			" ", "-",
		),
		defaultTags: []*tagger.Tag{
			tagger.NewTagUnsafe(exported.NameKey, tagger.MissingTagValue),
			tagger.NewTagUnsafe(exported.AliasKey, tagger.MissingTagValue),
			tagger.NewTagUnsafe(exported.MacVendorKey, tagger.MissingTagValue),
		},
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

func (c *Collector) Config() *collector.Config {
	return c.conf
}

func (c *Collector) DefaultOptions() map[string]string {
	return map[string]string{}
}

func (c *Collector) DefaultCollectInterval() time.Duration {
	return time.Second * 30
}

func (c *Collector) IsDaemon() bool { return true }

func (c *Collector) Name() string {
	return CollectorName
}

func (c *Collector) Tags() []string {
	return collector.HostTags(c.conf)
}

func (c *Collector) Collect(ctx context.Context) error {
	conn, err := dbus.SystemBus()
	if err != nil {
		zap.L().Error("failed to create dbus connection", zap.Error(err))
		return err
	}
	defer conn.Close()

	ag := agent.NewSimpleAgent()
	zctx := zap.L().With(
		zap.String("agentCapability", agent.CapDisplayOnly),
		zap.String("agentInterface", ag.Interface()),
	)

	err = agent.ExposeAgent(conn, ag, agent.CapDisplayOnly, false)
	if err != nil {
		zctx.Error("failed to expose agent", zap.Error(err))
		return err
	}
	defer agent.RemoveAgent(ag)

	a, err := adapter.GetDefaultAdapter()
	if err != nil {
		zctx.Error("failed to get default adapter", zap.Error(err))
		return err
	}
	defer a.Close()

	err = a.FlushDevices()
	if err != nil {
		zap.L().Error("failed to flush devices", zap.Error(err))
		return err
	}

	for {
		select {
		case <-ctx.Done():
			return nil

		default:
		}
		zctx.Info("starting discovery")
		err = a.StartDiscovery()
		if err == nil {
			zctx.Info("started discovery")
			break
		}
		zctx.Warn("failed to start discovery", zap.Error(err))
		wCtx, cancel := context.WithTimeout(ctx, time.Second)
		<-wCtx.Done()
		cancel()
	}

	// the devices seen during the last interval, by vendor
	seenDevices := make(map[string]map[string]struct{})
	// the vendors submitted for the previous interval
	reportedVendors := make(map[string]struct{})
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
			clear(seenDevices)
			devices, err := a.GetDevices()
			if err != nil {
				zap.L().Error("failed to get devices", zap.Error(err))
				return err
			}
			// once per collection: the tags of the host are the same for each device
			hostTags := c.Tags()
			for _, device := range devices {
				var newTags []*tagger.Tag
				if device.Properties.AddressType != "" {
					newTags = append(newTags, tagger.NewTagUnsafe("address-type", c.replacer.Replace(device.Properties.AddressType)))
				}
				alias := c.replacer.Replace(device.Properties.Alias)
				if alias != "" {
					newTags = append(newTags, tagger.NewTagUnsafe(exported.AliasKey, alias))
				}
				name := c.replacer.Replace(device.Properties.Name)
				if name != "" {
					newTags = append(newTags, tagger.NewTagUnsafe(exported.NameKey, name))
				}

				sort.Strings(device.Properties.UUIDs)
				h := fnv.NewHash()
				for _, elt := range device.Properties.UUIDs {
					h = fnv.AddString(h, elt)
				}

				macAddress := c.replacer.Replace(device.Properties.Address)
				vendor, ok := macvendor.GetVendor(macAddress)
				if ok {
					newTags = append(newTags, tagger.NewTagUnsafe(exported.MacVendorKey, vendor))
				}
				c.conf.Tagger.Update(macAddress, newTags...)
				tags := append(c.conf.Tagger.GetUnstableWithDefault(macAddress, c.defaultTags...),
					"mac:"+macAddress,

					"uuids-hash:"+strconv.FormatUint(h, 10),

					"connected:"+strconv.FormatBool(device.Properties.Connected),
					"trusted:"+strconv.FormatBool(device.Properties.Trusted),
					"blocked:"+strconv.FormatBool(device.Properties.Blocked),
					"paired:"+strconv.FormatBool(device.Properties.Paired),
				)
				dzctx := zctx.With(
					zap.String("name", name),
					zap.String("mac", macAddress),
					zap.String("alias", alias),
					zap.String("vendor", vendor),

					zap.String("addressType", device.Properties.AddressType),
					zap.Int16("rssi", device.Properties.RSSI),

					zap.Bool("connected", device.Properties.Connected),
					zap.Bool("trusted", device.Properties.Trusted),
					zap.Bool("blocked", device.Properties.Blocked),
					zap.Bool("paired", device.Properties.Paired),
				)
				dzctx.Debug("found device")

				c.measures.GaugeDeviation(&metrics.Sample{
					Name:  "bluetooth.rssi.dbm",
					Value: float64(device.Properties.RSSI),
					Time:  time.Now(),
					Host:  c.conf.Host,

					Tags: append(tags, hostTags...),
				}, c.conf.CollectInterval*2)

				err = a.RemoveDevice(device.Path())
				if err != nil {
					dzctx.Error("failed to remove device", zap.Error(err))
				}
				if vendor == "" {
					continue
				}
				_, ok = seenDevices[vendor]
				if !ok {
					seenDevices[vendor] = make(map[string]struct{})
				}
				seenDevices[vendor][macAddress] = struct{}{}
			}

			now := time.Now()
			for vendor := range reportedVendors {
				if _, ok := seenDevices[vendor]; ok {
					continue
				}
				// no more device: submit 0 once, otherwise the last count stays the latest value
				c.measures.GaugeDeviation(&metrics.Sample{
					Name:  "bluetooth.devices",
					Value: 0,
					Time:  now,
					Host:  c.conf.Host,
					Tags:  append(hostTags, "vendor:"+vendor),
				}, c.conf.CollectInterval*6)
				delete(reportedVendors, vendor)
			}
			for vendor := range seenDevices {
				reportedVendors[vendor] = struct{}{}
				nb := len(seenDevices[vendor])
				c.measures.GaugeDeviation(&metrics.Sample{
					Name:  "bluetooth.devices",
					Value: float64(nb),
					Time:  now,
					Host:  c.conf.Host,
					Tags:  append(hostTags, "vendor:"+vendor),
				}, c.conf.CollectInterval*6)
			}
			wCtx, cancel := context.WithTimeout(ctx, c.conf.CollectInterval)
			<-wCtx.Done()
			cancel()
		}
	}
}
