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
