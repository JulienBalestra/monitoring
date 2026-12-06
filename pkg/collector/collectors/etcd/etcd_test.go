package etcd

import (
	"testing"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"google.golang.org/protobuf/proto"
)

func TestGaugeToCounter(t *testing.T) {
	gauge := &dto.MetricFamily{
		Type: dto.MetricType_GAUGE.Enum(),
		Metric: []*dto.Metric{
			{Gauge: &dto.Gauge{Value: proto.Float64(3)}},
			{},
		},
	}
	gaugeToCounter(gauge)
	assert.Equal(t, dto.MetricType_COUNTER, gauge.GetType())
	assert.Equal(t, 3., gauge.Metric[0].GetCounter().GetValue())
	assert.Nil(t, gauge.Metric[0].Gauge)
	assert.Nil(t, gauge.Metric[1].Counter)

	// a later etcd version could expose it as a counter
	counter := &dto.MetricFamily{
		Type:   dto.MetricType_COUNTER.Enum(),
		Metric: []*dto.Metric{{Counter: &dto.Counter{Value: proto.Float64(5)}}},
	}
	assert.NotPanics(t, func() { gaugeToCounter(counter) })
	assert.Equal(t, dto.MetricType_COUNTER, counter.GetType())
	assert.Equal(t, 5., counter.Metric[0].GetCounter().GetValue())
}
