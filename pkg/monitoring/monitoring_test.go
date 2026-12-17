package monitoring

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
)

func newTestConfig(t *testing.T) *Config {
	t.Helper()
	conf := NewDefaultConfig()
	conf.Hostname = "test"
	conf.ConfigFile = filepath.Join(t.TempDir(), "missing.yaml")
	conf.DatadogClientConfig.SendInterval = time.Second * 35
	return conf
}

// NewMonitoring validates its configuration before reading the configuration file:
// reaching the missing file error means the validation passed.
func requireFileError(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestNewMonitoringSendInterval(t *testing.T) {
	conf := newTestConfig(t)
	conf.DatadogClientConfig.SendInterval = time.Second * 5
	_, err := NewMonitoring(conf)
	requireFileError(t, err)

	conf = newTestConfig(t)
	conf.DatadogClientConfig.SendInterval = time.Second * 4
	_, err = NewMonitoring(conf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SendInterval must be greater or equal to 5s")
}

func TestNewMonitoringHostTags(t *testing.T) {
	conf := newTestConfig(t)
	conf.HostTags = []string{"os:dd-wrt"}
	_, err := NewMonitoring(conf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "APP key is required")

	conf = newTestConfig(t)
	conf.HostTags = []string{"os:dd-wrt"}
	conf.DatadogClientConfig.DatadogAPPKey = "app-key"
	_, err = NewMonitoring(conf)
	requireFileError(t, err)

	conf = newTestConfig(t)
	conf.HostTags = []string{"invalid"}
	conf.DatadogClientConfig.DatadogAPPKey = "app-key"
	_, err = NewMonitoring(conf)
	require.Error(t, err)
	assert.NotErrorIs(t, err, os.ErrNotExist)

	// no host tags, no APP key needed
	_, err = NewMonitoring(newTestConfig(t))
	requireFileError(t, err)
}

func TestNewMonitoringMergesClientHostTags(t *testing.T) {
	// host tags set on the client config only still need the APP key
	conf := newTestConfig(t)
	conf.DatadogClientConfig.HostTags = []string{"env:prod"}
	_, err := NewMonitoring(conf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "APP key is required")

	conf = newTestConfig(t)
	conf.DatadogClientConfig.HostTags = []string{"invalid"}
	conf.DatadogClientConfig.DatadogAPPKey = "app-key"
	_, err = NewMonitoring(conf)
	require.Error(t, err)
	assert.NotErrorIs(t, err, os.ErrNotExist)
}

func TestMergeTags(t *testing.T) {
	assert.Nil(t, mergeTags(nil, nil))
	assert.Equal(t, []string{"env:prod", "os:dd-wrt"}, mergeTags([]string{"env:prod"}, []string{"os:dd-wrt", "env:prod"}))
	assert.Equal(t, []string{"os:dd-wrt"}, mergeTags(nil, []string{"os:dd-wrt", "os:dd-wrt"}))
}

// The Datadog logs intake reads the date, the status and the body of a log from these keys without a pipeline.
func TestDefaultZapConfigKeys(t *testing.T) {
	conf := NewDefaultConfig()
	enc := zapcore.NewJSONEncoder(conf.ZapConfig.EncoderConfig)
	buf, err := enc.EncodeEntry(zapcore.Entry{
		Level:   zapcore.ErrorLevel,
		Time:    time.UnixMilli(1609688235123),
		Message: "hello",
	}, nil)
	require.NoError(t, err)

	var log map[string]any
	d := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	d.UseNumber()
	require.NoError(t, d.Decode(&log))
	assert.Equal(t, json.Number("1609688235123"), log["timestamp"])
	assert.Equal(t, "error", log["level"])
	assert.Equal(t, "hello", log["message"])
	for _, k := range []string{"ts", "l", "m"} {
		assert.NotContains(t, log, k)
	}
}

// Datadog would read dpanic as debug and panic as info.
func TestDefaultZapConfigLevels(t *testing.T) {
	enc := zapcore.NewJSONEncoder(NewDefaultConfig().ZapConfig.EncoderConfig)
	for level, status := range map[zapcore.Level]string{
		zapcore.DebugLevel:  "debug",
		zapcore.InfoLevel:   "info",
		zapcore.WarnLevel:   "warn",
		zapcore.ErrorLevel:  "error",
		zapcore.DPanicLevel: "critical",
		zapcore.PanicLevel:  "alert",
		zapcore.FatalLevel:  "fatal",
	} {
		buf, err := enc.EncodeEntry(zapcore.Entry{Level: level, Time: time.Now(), Message: "m"}, nil)
		require.NoError(t, err)
		var log map[string]any
		require.NoError(t, json.Unmarshal(buf.Bytes(), &log))
		assert.Equal(t, status, log["level"], level.String())
	}
}
