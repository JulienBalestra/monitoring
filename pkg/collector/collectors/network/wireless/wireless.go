package wireless

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/macvendor"

	"go.uber.org/zap"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/JulienBalestra/monitoring/pkg/smallfile"
)

const (
	CollectorName = "network-wireless"

	wirelessMetricPrefix       = "network.wireless."
	wirelessDiscardRetryMetric = wirelessMetricPrefix + "discard.retry"

	optionSysClassPath = "sys-class-net-path"
	optionWirelessFile = "proc-net-wireless-file"
)

/*
cat /proc/net/wireless
Inter-| sta-|   Quality        |   Discarded packets               | Missed | WE
 face | tus | link level noise |  nwid  crypt   frag  retry   misc | beacon | 22
  eth1: 0000    5.  -256.  -84.       0      4      0   1413      0        0
  eth2: 0000    5.  -256.  -92.       0     15      0    656     14        0

*/

type Collector struct {
	conf     *collector.Config
	measures *metrics.Measures

	// deviceMacs caches the mac address of the devices until deviceMacsToUpdate
	deviceMacs         map[string]string
	deviceMacsToUpdate time.Time
}

func NewWireless(conf *collector.Config) collector.Collector {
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
		optionWirelessFile: "/proc/net/wireless",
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

// deviceMac returns the normalized mac address of device, the address file of sysfs ends with a newline.
func (c *Collector) deviceMac(sysClassPath, device string) (string, error) {
	mac, ok := c.deviceMacs[device]
	if ok {
		return mac, nil
	}
	var buf [64]byte
	b, err := smallfile.Read(sysClassPath+device+"/address", buf[:])
	if err != nil {
		return "", err
	}
	if len(b) == 0 {
		return "", errors.New("empty mac address for device " + device)
	}
	mac = macvendor.NormaliseMacAddressBytes(b)
	c.deviceMacs[device] = mac
	return mac, nil
}

func (c *Collector) Collect(_ context.Context) error {
	wirelessPath, ok := c.conf.Options[optionWirelessFile]
	if !ok {
		zap.L().Error("missing option", zap.String("options", optionWirelessFile))
		return errors.New("missing option " + optionWirelessFile)
	}

	sysClassPath, ok := c.conf.Options[optionSysClassPath]
	if !ok {
		zap.L().Error("missing option", zap.String("options", optionSysClassPath))
		return errors.New("missing option " + optionSysClassPath)
	}

	file, err := os.Open(wirelessPath)
	if err != nil {
		return err
	}
	defer file.Close()

	now := time.Now()
	if c.deviceMacs == nil || now.After(c.deviceMacsToUpdate) {
		c.deviceMacs = make(map[string]string)
		c.deviceMacsToUpdate = now.Add(time.Minute * 5)
	}
	reader := bufio.NewReader(file)
	hostTags := c.Tags()
	l := 0
	for {
		// TODO improve this reader
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
		if l < 2 {
			l++
			continue
		}
		fields := bytes.Fields(line)
		//                                    eth1:
		//                                        ^
		if len(fields) < 9 || len(fields[0]) < 2 || fields[0][len(fields[0])-1] != ':' {
			zap.L().Debug("ignoring wireless line", zap.ByteString("line", line))
			continue
		}
		device, noise, discardRetry := string(fields[0][:len(fields[0])-1]), string(fields[4]), string(fields[8])

		deviceMac, err := c.deviceMac(sysClassPath, device)
		if err != nil {
			zap.L().Error("failed to parse device", zap.Error(err))
			continue
		}
		tags := append(hostTags, "device:"+device, "mac:"+deviceMac)

		noiseV, err := strconv.ParseFloat(noise, 64)
		if err != nil {
			zap.L().Error("failed to parse noise", zap.Error(err))
			continue
		}
		c.measures.GaugeDeviation(&metrics.Sample{
			Name:  wirelessMetricPrefix + "noise",
			Value: noiseV,
			Time:  now,
			Host:  c.conf.Host,
			Tags:  tags,
		}, c.conf.CollectInterval*60)

		discardRetryV, err := strconv.ParseFloat(discardRetry, 64)
		if err != nil {
			zap.L().Error("failed to parse discard/retry", zap.Error(err))
			continue
		}
		_ = c.measures.Count(&metrics.Sample{
			Name:  wirelessDiscardRetryMetric,
			Value: discardRetryV,
			Time:  now,
			Host:  c.conf.Host,
			Tags:  tags,
		})
	}
	return nil
}
