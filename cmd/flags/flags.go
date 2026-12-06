package flags

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/datadog"
	"github.com/JulienBalestra/monitoring/pkg/datadog/forward"
	"github.com/JulienBalestra/monitoring/pkg/monitoring"
	"github.com/spf13/pflag"
	"go.uber.org/zap"
)

const (
	DatadogAPIKeyFlag         = "datadog-api-key"
	DatadogAPPKeyFlag         = "datadog-app-key"
	DatadogClientSendInterval = "datadog-client-send-interval"

	HostnameFlag = "hostname"
)

func AddFlags(fs *pflag.FlagSet, monitoringConfig *monitoring.Config) {
	hostname, err := os.Hostname()
	if err != nil {
		// TODO
	}
	hostname = strings.ToLower(hostname)

	fs.StringSliceVar(&monitoringConfig.HostTags, "datadog-host-tags", nil, "Datadog host tags, comma-separated key:value (requires the APP key)")
	fs.StringVarP(&monitoringConfig.DatadogClientConfig.DatadogAPIKey, DatadogAPIKeyFlag, "i", "", "Datadog API key, defaults to $DATADOG_API_KEY (required)")
	fs.StringVarP(&monitoringConfig.DatadogClientConfig.DatadogAPPKey, DatadogAPPKeyFlag, "p", "", "Datadog APP key, defaults to $DATADOG_APP_KEY (required with --datadog-host-tags)")
	fs.StringVar(&monitoringConfig.Hostname, HostnameFlag, hostname, "host name reported on metrics and logs")
	fs.DurationVar(&monitoringConfig.DatadogClientConfig.SendInterval, DatadogClientSendInterval, time.Second*35, "interval between two sends to the Datadog API, >= "+datadog.MinimalSendInterval.String())
	fs.StringVarP(&monitoringConfig.ConfigFile, "config-file", "c", "/etc/monitoring/config.yaml", "YAML file listing the collectors to run")
	fs.StringVar(&monitoringConfig.ZapLevel, "log-level", "info", fmt.Sprintf("log level: %s, %s, %s, %s, %s, %s, %s", zap.DebugLevel, zap.InfoLevel, zap.WarnLevel, zap.ErrorLevel, zap.DPanicLevel, zap.PanicLevel, zap.FatalLevel))
	fs.StringSliceVar(&monitoringConfig.ZapConfig.OutputPaths, "log-output", append(monitoringConfig.ZapConfig.OutputPaths, forward.DatadogZapOutput), "comma-separated log outputs: stdout, stderr, a file path, "+forward.DatadogZapOutput)
}
