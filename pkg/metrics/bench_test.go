package metrics

import (
	"strconv"
	"testing"
	"time"
)

func BenchmarkMeasuresCount(b *testing.B) {
	ch := make(chan Series, 1)
	go func() {
		for range ch {
		}
	}()
	defer close(ch)
	m := NewMeasures(ch)
	samples := make([]*Sample, 64)
	now := time.Now()
	for i := range samples {
		samples[i] = &Sample{
			Name: "metric",
			Host: "host",
			Tags: []string{"collector:bench", "device:eth" + strconv.Itoa(i), "os:linux"},
		}
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		s := *samples[i%len(samples)]
		s.Value = float64(i)
		s.Time = now.Add(time.Duration(i) * time.Second)
		_ = m.Count(&s)
	}
}

func BenchmarkAggregationStore(b *testing.B) {
	st := NewAggregationStore()
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		st.Aggregate(&Series{
			Metric:   "metric",
			Points:   [][2]float64{{float64(i), 1}},
			Type:     TypeCount,
			Interval: 10,
			Host:     "host",
			Tags:     []string{"device:eth" + strconv.Itoa(i%64)},
		})
		if i%1000 == 0 {
			st.Reset()
		}
	}
}

// BenchmarkAggregationStoreSend aggregates the series of a send interval, takes them for the payload and resets the store.
func BenchmarkAggregationStoreSend(b *testing.B) {
	const keys, points = 500, 3
	series := make([]Series, 0, keys*points)
	for p := range points {
		for k := range keys {
			series = append(series, Series{
				Metric:   "metric",
				Points:   [][2]float64{{float64(p), 1}},
				Type:     TypeCount,
				Interval: 10,
				Host:     "host",
				Tags:     []string{"device:eth" + strconv.Itoa(k)},
			})
		}
	}
	st := NewAggregationStore()
	var payload []Series
	b.ReportAllocs()
	for b.Loop() {
		for i := range series {
			st.Aggregate(&series[i])
		}
		payload = st.AppendSeries(payload[:0])
		st.Reset()
	}
	_ = payload
}
