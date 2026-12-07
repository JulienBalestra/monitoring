package metrics

import (
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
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
