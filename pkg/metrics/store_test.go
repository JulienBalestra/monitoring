package metrics

import (
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	host       = "host"
	metricName = "custom.metric"
	tag1       = "role:web"
	tag2       = "tier:db"
)

func TestNewAggregateStore(t *testing.T) {
	ts1 := float64(time.Now().Unix())
	ts2 := float64(time.Now().Unix() + 1)
	old := float64(time.Now().Add(-time.Hour * 2).Unix())
	for n, tc := range map[string]struct {
		series         []*Series
		expectedSeries []Series
	}{
		"nothing": {
			[]*Series{},
			[]Series{},
		},
		"same": {
			[]*Series{
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts1,
							2,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag1, tag2},
				},
			},
			[]Series{
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts1,
							2,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag1, tag2},
				},
			},
		},
		"one aggregation": {
			[]*Series{
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts1,
							2,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag1, tag2},
				},
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts2,
							5,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag1, tag2},
				},
			},
			[]Series{
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts1,
							2,
						},
						{
							ts2,
							5,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag1, tag2},
				},
			},
		},
		"no aggregation missing tag": {
			[]*Series{
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts1,
							2,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag2},
				},
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts2,
							5,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag1, tag2},
				},
			},
			[]Series{
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts1,
							2,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag2},
				},
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts2,
							5,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag1, tag2},
				},
			},
		},
		"garbage collection of one point": {
			[]*Series{
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts1,
							2,
						},
						{
							ts2,
							4,
						},
						{
							old,
							6,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag2},
				},
			},
			[]Series{
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							ts1,
							2,
						},
						{
							ts2,
							4,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag2},
				},
			},
		},
		"garbage collection of all points": {
			[]*Series{
				{
					Metric: metricName,
					Points: [][2]float64{
						{
							old,
							6,
						},
					},
					Type: TypeGauge,
					Host: host,
					Tags: []string{tag2},
				},
			},
			[]Series{},
		},
	} {
		t.Run(n, func(t *testing.T) {
			s := NewAggregationStore()
			l := 0
			for _, se := range tc.series {
				l += s.Aggregate(se)
			}
			s.GarbageCollect(DatadogMetricsMaxAge())
			r := s.Series()
			sort.Slice(r, func(i, j int) bool {
				return len(r[i].Tags) < len(r[j].Tags)
			})
			assert.Equal(t, tc.expectedSeries, r)
		})
	}
}

func TestAggregateTagsInAnyOrder(t *testing.T) {
	st := NewAggregationStore()
	assert.Equal(t, 0, st.Aggregate(&Series{Metric: metricName, Points: [][2]float64{{1, 1}}, Host: host, Tags: []string{tag1, tag2}}))
	assert.Equal(t, 1, st.Aggregate(&Series{Metric: metricName, Points: [][2]float64{{2, 2}}, Host: host, Tags: []string{tag2, tag1}}))
	assert.Equal(t, 0, st.Aggregate(&Series{Metric: metricName, Points: [][2]float64{{3, 3}}, Host: host, Tags: []string{tag1, tag1}}))
	assert.Equal(t, 2, st.Len())
}

// The store never writes in the series of the senders, nor in their points.
func TestAggregateKeepsTheSenderSeries(t *testing.T) {
	now := float64(time.Now().Unix())
	old := float64(time.Now().Add(-2 * time.Hour).Unix())
	// spare capacity: an append in place would be visible to the sender
	points := make([][2]float64, 2, 4)
	points[0], points[1] = [2]float64{old, 1}, [2]float64{now, 2}
	sent := &Series{Metric: metricName, Points: points, Host: host}
	st := NewAggregationStore()
	st.Aggregate(sent)
	st.Aggregate(&Series{Metric: metricName, Points: [][2]float64{{now + 1, 3}}, Host: host})
	assert.Len(t, sent.Points, 2)
	assert.Equal(t, [2]float64{}, points[:3][2], "no append in the spare capacity")

	assert.Equal(t, 1, st.GarbageCollect(DatadogMetricsMaxAge()))
	assert.Equal(t, [][2]float64{{old, 1}, {now, 2}}, points, "no compaction in place")
	assert.Equal(t, [][2]float64{{now, 2}, {now + 1, 3}}, st.Series()[0].Points)
}

// After a garbage collection, the series moved in the store are still found by Aggregate.
func TestAggregateAfterGarbageCollect(t *testing.T) {
	st := NewAggregationStore()
	series := func(metric string, ts float64) *Series {
		return &Series{Metric: metric, Points: [][2]float64{{ts, 1}}, Type: TypeGauge, Host: "host"}
	}
	st.Aggregate(series("old", 1), series("kept", 10), series("mixed", 1), series("older", 2))
	st.Aggregate(series("mixed", 20))
	assert.Equal(t, 3, st.GarbageCollect(5))
	require.Equal(t, 2, st.Len())

	assert.Equal(t, 2, st.Aggregate(series("kept", 30), series("mixed", 30)))
	assert.Equal(t, 0, st.Aggregate(series("old", 30)))
	got := st.Series()
	require.Len(t, got, 3)
	assert.Equal(t, "kept", got[0].Metric)
	assert.Equal(t, [][2]float64{{10, 1}, {30, 1}}, got[0].Points)
	assert.Equal(t, "mixed", got[1].Metric)
	assert.Equal(t, [][2]float64{{20, 1}, {30, 1}}, got[1].Points)
	assert.Equal(t, "old", got[2].Metric)
	assert.Equal(t, [][2]float64{{30, 1}}, got[2].Points)
}

func TestAggregationStoreReset(t *testing.T) {
	st := NewAggregationStore()
	aggregate := func(n int) {
		for i := range n {
			st.Aggregate(&Series{Metric: "m", Points: [][2]float64{{1, 1}}, Host: "host", Tags: []string{"i:" + strconv.Itoa(i)}})
		}
	}
	aggregate(500)
	payload := st.AppendSeries(nil)
	st.Reset()
	assert.Zero(t, st.Len())
	assert.Empty(t, st.Series())
	// the copy taken before the reset is intact
	require.Len(t, payload, 500)
	assert.Equal(t, [][2]float64{{1, 1}}, payload[499].Points)
	// the store keeps its memory for a similar interval
	aggregate(400)
	assert.Equal(t, 400, st.Len())
	capacity := cap(st.series)
	st.Reset()
	assert.Equal(t, capacity, cap(st.series))
	// and releases it after a smaller one
	aggregate(10)
	st.Reset()
	assert.Less(t, cap(st.series), capacity)
	aggregate(10)
	assert.Equal(t, 10, st.Len())
	assert.Equal(t, 0, st.Aggregate(&Series{Metric: "m", Points: [][2]float64{{1, 1}}, Host: "host", Tags: []string{"i:10"}}))
	assert.Equal(t, 1, st.Aggregate(&Series{Metric: "m", Points: [][2]float64{{2, 1}}, Host: "host", Tags: []string{"i:3"}}))
}
