package metrics

import (
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetricCount(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		prevMetric *Sample
		newMetric  *Sample
		exp        *Series
		err        bool
	}{
		"1": {
			&Sample{
				Name:  "metric",
				Value: 1,
				Time:  now,
				Host:  "host",
				Tags:  []string{},
			},
			&Sample{
				Name:  "metric",
				Value: 2,
				Time:  now.Add(time.Second),
				Host:  "host",
				Tags:  []string{},
			},
			&Series{
				Metric: "metric",
				Points: [][2]float64{
					{float64(now.Add(time.Second).Unix()), 1},
				},
				Type:     TypeCount,
				Interval: 1,
				Host:     "host",
				Tags:     []string{},
			},
			false,
		},
		"1:tags": {
			&Sample{
				Name:  "metric",
				Value: 1,
				Time:  now,
				Host:  "host",
				Tags:  []string{},
			},
			&Sample{
				Name:  "metric",
				Value: 2,
				Time:  now.Add(time.Second),
				Host:  "host",
				Tags:  []string{"1:1"},
			},
			&Series{
				Metric: "metric",
				Points: [][2]float64{
					{float64(now.Add(time.Second).Unix()), 1},
				},
				Type:     TypeCount,
				Interval: 1,
				Host:     "host",
				Tags:     []string{"1:1"},
			},
			false,
		},
		"-1": {
			&Sample{
				Name:  "metric",
				Value: 1,
				Time:  now,
				Host:  "host",
				Tags:  []string{},
			},
			&Sample{
				Name:  "metric",
				Value: 0,
				Time:  now.Add(time.Second),
				Host:  "host",
				Tags:  []string{"1:1"},
			},
			nil,
			true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := tc.prevMetric.Count(tc.newMetric)
			if tc.err {
				assert.Error(t, err)
				assert.Nil(t, s)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.exp, s)
			assert.Equal(t, tc.prevMetric.Hash(), tc.prevMetric.Hash())
		})
	}
}

func TestMetricCountIsCountNegative(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		prevMetric *Sample
		newMetric  *Sample
		err        bool
	}{
		"2-1": {
			&Sample{
				Name:  "metric",
				Value: 2,
				Time:  now,
				Host:  "host",
				Tags:  []string{},
			},
			&Sample{
				Name:  "metric",
				Value: 1,
				Time:  now.Add(time.Second),
				Host:  "host",
				Tags:  []string{},
			},
			false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, err := tc.prevMetric.Count(tc.newMetric)
			require.True(t, IsCountNegative(err))
			require.Nil(t, m)
		})
	}
}

func TestMetricHash(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		one *Sample
		two *Sample
	}{
		"1": {
			&Sample{
				Name:  "metric",
				Value: 1,
				Time:  now,
				Host:  "host",
				Tags:  []string{"one", "two"},
			},
			&Sample{
				Name:  "metric",
				Value: 1,
				Time:  now,
				Host:  "host",
				Tags:  []string{"two", "one"},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.one.Hash(), tc.two.Hash())
		})
	}
}

func TestGaugeDeviation(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		sample    *Sample
		deviation bool
		maxAge    time.Duration
		len       int
	}{
		"true:0:2": {
			&Sample{
				Name:  "metric",
				Value: 1,
				Time:  now,
				Host:  "host",
				Tags:  []string{"one", "two"},
			},
			true,
			0,
			2,
		},
		"false:0:1": {
			&Sample{
				Name:  "metric",
				Value: 1,
				Time:  now,
				Host:  "host",
				Tags:  []string{"one", "two"},
			},
			false,
			time.Hour,
			1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			ch := make(chan Series, 10)
			defer close(ch)
			m := NewMeasures(ch)
			assert.True(t, m.GaugeDeviation(tc.sample, tc.maxAge))
			assert.Equal(t, tc.deviation, m.GaugeDeviation(tc.sample, tc.maxAge))
			assert.Len(t, ch, tc.len, ch)
			// 0 will discard the deviation
			assert.True(t, m.GaugeDeviation(tc.sample, 0))
			assert.Len(t, ch, tc.len+1, ch)
			m.maxAge = 0
			m.Purge()
			assert.True(t, m.GaugeDeviation(tc.sample, time.Hour*24))
			assert.False(t, m.GaugeDeviation(tc.sample, time.Hour*24))
		})
	}
}

// Hash reads the tags of the sample: they may be shared with series read by the client concurrently.
func TestMetricHashKeepsTags(t *testing.T) {
	tags := []string{"z:1", "a:1", "m:1"}
	s := &Sample{Name: "metric", Host: "host", Tags: tags}
	h := s.Hash()
	assert.Equal(t, []string{"z:1", "a:1", "m:1"}, tags)
	assert.Equal(t, h, (&Sample{Name: "metric", Host: "host", Tags: []string{"a:1", "m:1", "z:1"}}).Hash())
	assert.NotEqual(t, h, (&Sample{Name: "metric", Host: "host", Tags: []string{"a:1", "m:1", "z:1", "z:1"}}).Hash())
	assert.NotEqual(t, h, (&Sample{Name: "metric", Host: "host"}).Hash())
}

// The plain sums of the FNV hashes of these tag sets collide.
func TestMetricHashTagSets(t *testing.T) {
	for _, tc := range [][2][]string{
		{{"k:0", "k:3"}, {"k:1", "k:2"}},
		{{"src_port:1000", "dst_port:2003"}, {"src_port:1001", "dst_port:2002"}},
		{{"device:eth0", "vlan:3"}, {"device:eth1", "vlan:2"}},
	} {
		one := &Sample{Name: "metric", Host: "host", Tags: tc[0]}
		two := &Sample{Name: "metric", Host: "host", Tags: tc[1]}
		assert.NotEqual(t, one.Hash(), two.Hash(), tc)
	}
	// exhaustive on small sets: no collision between the pairs of 64 tags
	seen := make(map[uint64][2]int)
	for i := 0; i < 64; i++ {
		for j := i + 1; j < 64; j++ {
			h := (&Sample{Tags: []string{"k:" + strconv.Itoa(i), "k:" + strconv.Itoa(j)}}).Hash()
			prev, ok := seen[h]
			assert.False(t, ok, "%v collides with %d %d", prev, i, j)
			seen[h] = [2]int{i, j}
		}
	}
}

func BenchmarkSampleHash(b *testing.B) {
	s := &Sample{
		Name:  "metric",
		Value: 1,
		Time:  time.Now(),
		Host:  "host",
		Tags:  []string{"one", "two"},
	}
	b.ReportAllocs()
	for b.Loop() {
		s.Hash()
	}
}

func TestMetricHashSeparator(t *testing.T) {
	for name, tc := range map[string]struct {
		one *Sample
		two *Sample
	}{
		"name:host": {
			&Sample{Name: "ab", Host: "c"},
			&Sample{Name: "a", Host: "bc"},
		},
		"host:tag": {
			&Sample{Name: "metric", Host: "host", Tags: []string{"a:b"}},
			&Sample{Name: "metric", Host: "hosta:b"},
		},
		"tags": {
			&Sample{Name: "metric", Host: "host", Tags: []string{"a:b", "c:d"}},
			&Sample{Name: "metric", Host: "host", Tags: []string{"a:bc:d"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.NotEqual(t, tc.one.Hash(), tc.two.Hash())
		})
	}
}

func TestIncr(t *testing.T) {
	now := time.Now()
	ch := make(chan Series, 10)
	m := NewMeasures(ch)
	sample := func(v float64, after time.Duration) *Sample {
		return &Sample{Name: "metric", Value: v, Time: now.Add(after), Host: "host", Tags: []string{"a:b"}}
	}

	// the first increment of a series is sent without interval
	require.NoError(t, m.Incr(sample(3, 0)))
	require.Len(t, ch, 1)
	assert.Equal(t, Series{
		Metric: "metric",
		Points: [][2]float64{{float64(now.Unix()), 3}},
		Type:   TypeCount,
		Host:   "host",
		Tags:   []string{"a:b"},
	}, <-ch)

	// then over the time since the previous increment
	require.NoError(t, m.Incr(sample(2, 25*time.Second)))
	require.Len(t, ch, 1)
	s := <-ch
	assert.Equal(t, 2., s.Points[0][1])
	assert.Equal(t, 25., s.Interval)

	// a zero increment sends nothing
	require.NoError(t, m.Incr(sample(0, 30*time.Second)))
	assert.Len(t, ch, 0)

	// an increment at the same time is an error
	assert.Error(t, m.Incr(sample(1, 30*time.Second)))
	assert.Len(t, ch, 0)

	// a negative increment is an error
	assert.True(t, IsCountNegative(m.Incr(sample(-1, 40*time.Second))))
	assert.Len(t, ch, 0)
	assert.Equal(t, 2., m.GetTotalSubmittedSeries())
}

func TestIncrWithInterval(t *testing.T) {
	now := time.Now()
	ch := make(chan Series, 10)
	m := NewMeasures(ch)
	sample := func(v float64, after time.Duration) *Sample {
		return &Sample{Name: "metric", Value: v, Time: now.Add(after), Host: "host", Tags: []string{"a:b"}}
	}

	// each increment is sent over the given interval, even an hour after the previous one
	for _, after := range []time.Duration{0, time.Hour} {
		require.NoError(t, m.IncrWithInterval(sample(3, after), 10*time.Second))
		require.Len(t, ch, 1)
		assert.Equal(t, Series{
			Metric:   "metric",
			Points:   [][2]float64{{float64(now.Add(after).Unix()), 3}},
			Type:     TypeCount,
			Interval: 10,
			Host:     "host",
			Tags:     []string{"a:b"},
		}, <-ch)
	}
	// no state is kept
	assert.Len(t, m.counter, 0)

	// at the same time: two collectors' windows, both are sent
	require.NoError(t, m.IncrWithInterval(sample(1, time.Hour), 10*time.Second))
	assert.Len(t, ch, 1)
	<-ch

	require.NoError(t, m.IncrWithInterval(sample(0, 2*time.Hour), 10*time.Second))
	assert.Len(t, ch, 0)
	assert.True(t, IsCountNegative(m.IncrWithInterval(sample(-1, 2*time.Hour), 10*time.Second)))
	assert.Len(t, ch, 0)
	assert.Equal(t, 3., m.GetTotalSubmittedSeries())
}

// The count intervals within a second of the previous one keep it: the series stays one series in the payload.
func TestCountIntervalJitter(t *testing.T) {
	now := time.Now()
	ch := make(chan Series, 10)
	m := NewMeasures(ch)
	sample := func(v float64, after time.Duration) *Sample {
		return &Sample{Name: "metric", Value: v, Time: now.Add(after), Host: "host", Tags: []string{"a:b"}}
	}
	require.NoError(t, m.Count(sample(0, 0)))
	var intervals []float64
	for i, after := range []time.Duration{
		10 * time.Second,
		19400 * time.Millisecond, // 9.4s
		30600 * time.Millisecond, // 11.2s
		40 * time.Second,         // zero count: keeps the interval
		50 * time.Second,         // 10s
		80 * time.Second,         // 30s: the collect interval changed
		109 * time.Second,        // 29s
	} {
		v := float64(i + 1)
		if after == 40*time.Second {
			v = float64(i)
		}
		require.NoError(t, m.Count(sample(v, after)))
		if len(ch) == 1 {
			intervals = append(intervals, (<-ch).Interval)
		}
	}
	assert.Equal(t, []float64{10, 10, 10, 10, 30, 30}, intervals)

	// Incr too, after its first increment without interval
	for _, after := range []time.Duration{0, 10 * time.Second, 21 * time.Second, 32 * time.Second, 44 * time.Second} {
		require.NoError(t, m.Incr(&Sample{Name: "incr", Value: 1, Time: now.Add(after), Host: "host"}))
	}
	require.Len(t, ch, 5)
	// 10s, 11s, 11s then 12s: two seconds away from 10s
	for _, exp := range []float64{0, 10, 10, 10, 12} {
		assert.Equal(t, exp, (<-ch).Interval)
	}
}

func TestGaugeDeviationAndPurgeAge(t *testing.T) {
	ch := make(chan Series, 10)
	m := NewMeasuresWithMaxAge(ch, time.Hour)
	sample := &Sample{Name: "metric", Value: 1, Time: time.Now(), Host: "host"}
	assert.True(t, m.GaugeDeviation(sample, time.Minute))
	assert.False(t, m.GaugeDeviation(sample, time.Minute))
	// the age of the stored point is from the time of its sample
	old := Sample{Name: "old", Value: 1, Time: time.Now().Add(-2 * time.Minute), Host: "host"}
	assert.True(t, m.GaugeDeviation(&old, time.Minute))
	assert.False(t, m.GaugeDeviation(&old, 3*time.Minute))

	// the zero time saturates instead of overflowing: always too old
	zero := Sample{Name: "zero", Value: 1, Host: "host"}
	assert.True(t, m.GaugeDeviation(&zero, time.Minute))
	assert.True(t, m.GaugeDeviation(&zero, time.Minute))
	require.NoError(t, m.Count(&Sample{Name: "count", Value: 1, Time: time.Now().Add(-30 * time.Minute)}))

	// the purge waits for maxAge since the previous one
	m.purge = m.purge.Add(-2 * time.Hour)
	counts, deviations := m.Purge()
	assert.Zero(t, counts)
	// only the zero time is older than maxAge
	assert.Equal(t, 1., deviations)
	assert.Len(t, m.deviation, 2)
	assert.Len(t, m.counter, 1)
}

func TestElapsed(t *testing.T) {
	assert.Equal(t, 3*time.Second, elapsed(int64(time.Second), int64(4*time.Second)))
	assert.Equal(t, -3*time.Second, elapsed(int64(4*time.Second), int64(time.Second)))
	assert.Equal(t, time.Duration(math.MaxInt64), elapsed(math.MinInt64, 1))
	assert.Equal(t, time.Duration(math.MinInt64), elapsed(1, math.MinInt64))
	assert.Equal(t, time.Duration(math.MaxInt64), elapsed(-1, math.MaxInt64))
	assert.Equal(t, time.Duration(math.MinInt64+1), elapsed(0, math.MinInt64+1))
}

func TestMeasuresCountDoesNotAllocateTheSample(t *testing.T) {
	ch := make(chan Series, 1)
	m := NewMeasures(ch)
	now := time.Now()
	i := 0
	allocs := testing.AllocsPerRun(100, func() {
		i++
		_ = m.Count(&Sample{Name: "metric", Value: float64(i), Time: now.Add(time.Duration(i) * time.Second), Host: "host"})
		select {
		case <-ch:
		default:
		}
	})
	// the points of the series only
	assert.LessOrEqual(t, allocs, 1.)
}
