package datadog

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// appendSeries must write the same bytes as encoding/json, which the payloads used before it.
func TestAppendSeriesMatchesEncodingJSON(t *testing.T) {
	for name, s := range map[string]metrics.Series{
		"zero":       {},
		"empty":      {Points: [][2]float64{}, Tags: []string{}},
		"count":      benchSeries(1)[0],
		"gauge":      {Metric: "m", Points: [][2]float64{{1700000000, 1.5}}, Type: metrics.TypeGauge, Host: "h", Tags: []string{"a:b"}},
		"no type":    {Metric: "m", Points: [][2]float64{{1, 2}, {3, 4}}, Interval: 10},
		"negative":   {Points: [][2]float64{{-1, -2.25}, {-1e15, -1e16}}},
		"zeros":      {Points: [][2]float64{{0, math.Copysign(0, -1)}}, Interval: math.Copysign(0, -1)},
		"small":      {Points: [][2]float64{{1e-6, 1e-7}, {-1e-7, 123e-20}, {0.1, 0.000001}}},
		"big":        {Points: [][2]float64{{1e20, 1e21}, {-1e21, 1.7976931348623157e308}}},
		"integers":   {Points: [][2]float64{{1e15 - 1, 1e15}, {1 << 53, 1<<53 + 2}, {999999999999999, 4503599627370497}}},
		"fractions":  {Points: [][2]float64{{123.456, 1.0 / 3}, {2.5e-5, 5e-324}}, Interval: 9.5},
		"html":       {Metric: "<a&b>", Host: "x>y", Tags: []string{"k:<script>&amp;"}},
		"escapes":    {Metric: "a\"b\\c", Host: "\b\f\n\r\t", Tags: []string{"\x00\x01\x1f\x7f", "a/b"}},
		"utf8":       {Metric: "é", Host: "日本", Tags: []string{"ssid:café 📶", "  "}},
		"bad utf8":   {Metric: "\xff", Host: "a\xc3", Tags: []string{"\xed\xa0\x80", "x\xe2\x80"}},
		"empty tags": {Metric: "m", Tags: []string{""}},
	} {
		t.Run(name, func(t *testing.T) {
			exp, err := json.Marshal(&s)
			require.NoError(t, err)
			b, err := appendSeries(nil, &s)
			require.NoError(t, err)
			assert.Equal(t, string(exp), string(b))
		})
	}
}

func TestAppendSeriesNonFinite(t *testing.T) {
	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		for _, s := range []metrics.Series{
			{Points: [][2]float64{{f, 1}}},
			{Points: [][2]float64{{1, f}}},
			{Interval: f},
		} {
			_, err := json.Marshal(&s)
			require.Error(t, err)
			_, err = appendSeries(nil, &s)
			assert.Error(t, err)
		}
	}
}

func FuzzAppendSeries(f *testing.F) {
	f.Add("network.statistics.rx_bytes", "router", "device:eth0", 1700000000., 42., 10.)
	f.Add("<m>", "h ", "\xff\x00", -0.5, 1e-7, 1e21)
	f.Fuzz(func(t *testing.T, metric, host, tag string, ts, v, interval float64) {
		s := metrics.Series{
			Metric:   metric,
			Points:   [][2]float64{{ts, v}, {v, ts}},
			Type:     metrics.TypeCount,
			Interval: interval,
			Host:     host,
			Tags:     []string{tag, metric},
		}
		exp, expErr := json.Marshal(&s)
		b, err := appendSeries(nil, &s)
		if expErr != nil {
			if err == nil {
				t.Fatalf("no error, encoding/json: %v", expErr)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if string(exp) != string(b) {
			t.Fatalf("\n got %s\nwant %s", b, exp)
		}
	})
}

func BenchmarkAppendSeries(b *testing.B) {
	series := benchSeries(500)
	var buf []byte
	b.ReportAllocs()
	for b.Loop() {
		buf = buf[:0]
		for i := range series {
			buf, _ = appendSeries(buf, &series[i])
		}
	}
}
