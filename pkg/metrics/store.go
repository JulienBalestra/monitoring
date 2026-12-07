package metrics

import (
	"slices"
	"sync"
	"time"

	"github.com/JulienBalestra/dry/pkg/fnv"
)

const SeriesMaxAge = time.Hour

func DatadogMetricsMaxAge() float64 {
	return float64(time.Now().Add(-SeriesMaxAge).Unix())
}

type AggregationStore struct {
	mu *sync.RWMutex
	// index maps the hash of each series to its position in series and keys
	index  map[uint64]int
	series []Series
	keys   []uint64
}

func NewAggregationStore() *AggregationStore {
	return &AggregationStore{
		index: make(map[uint64]int),
		mu:    &sync.RWMutex{},
	}
}

// Reset empties the store, keeping its memory for the series of the next send interval:
// the series of a host are about the same from one interval to the next.
// The memory is released when the store held much more than its series, like after an outage.
func (st *AggregationStore) Reset() {
	st.mu.Lock()
	n := len(st.series)
	if cap(st.series) > 2*n+64 {
		st.index = make(map[uint64]int, n)
		st.series = make([]Series, 0, n)
		st.keys = make([]uint64, 0, n)
	} else {
		clear(st.index)
		// no reference to the points and tags of the sent series
		clear(st.series)
		st.series = st.series[:0]
		st.keys = st.keys[:0]
	}
	st.mu.Unlock()
}

// GarbageCollect removes the points older than threshold, and the series left without points.
func (st *AggregationStore) GarbageCollect(threshold float64) int {
	gc := 0
	if threshold == 0 {
		return gc
	}
	st.mu.Lock()
	w := 0
	for i := range st.series {
		v := &st.series[i]
		n := 0
		for _, p := range v.Points {
			if p[0] >= threshold {
				n++
			}
		}
		gc += len(v.Points) - n
		if n == 0 {
			delete(st.index, st.keys[i])
			continue
		}
		if n != len(v.Points) {
			v.Points = filterPoints(v.Points, n, func(p [2]float64) bool { return p[0] >= threshold })
		}
		if w != i {
			st.series[w], st.keys[w] = *v, st.keys[i]
			st.index[st.keys[w]] = w
		}
		w++
	}
	clear(st.series[w:])
	st.series, st.keys = st.series[:w], st.keys[:w]
	st.mu.Unlock()
	return gc
}

// filterPoints returns the n points of points that keep reports, in a new slice:
// the points may share their backing array with the sender of the series, they are never written.
func filterPoints(points [][2]float64, n int, keep func([2]float64) bool) [][2]float64 {
	kept := make([][2]float64, 0, n)
	for _, p := range points {
		if keep(p) {
			kept = append(kept, p)
		}
	}
	return kept
}

// Series returns a copy of the stored series, in the order they were first aggregated.
func (st *AggregationStore) Series() []Series {
	st.mu.RLock()
	series := make([]Series, len(st.series))
	copy(series, st.series)
	st.mu.RUnlock()
	return series
}

// AppendSeries appends the stored series to dst, like Series without allocating once dst is big enough.
// The series share their points and tags with the store until its next Reset.
func (st *AggregationStore) AppendSeries(dst []Series) []Series {
	st.mu.RLock()
	dst = append(dst, st.series...)
	st.mu.RUnlock()
	return dst
}

// Aggregate stores the series, appending the points of the ones already stored with the same
// metric, host, type, interval and tags, in any order. It returns the number of series appended.
func (st *AggregationStore) Aggregate(series ...*Series) int {
	matchingSeries := 0
	st.mu.Lock()
	for _, s := range series {
		h := fnv.NewHash()
		h = fnv.AddString(h, s.Metric)
		h = fnv.Add(h, hashSeparator)
		h = fnv.AddString(h, s.Host)
		h = fnv.Add(h, hashSeparator)
		h = fnv.AddString(h, s.Type)
		h = fnv.Add(h, hashSeparator)
		h = fnv.Add(h, uint64(int64(s.Interval)))
		h = hashTags(h, s.Tags)
		i, ok := st.index[h]
		if !ok {
			// a copy, with clipped points: the store never writes in the caller's series nor in its slices,
			// the appends of the next points allocate instead of using the spare capacity
			stored := *s
			stored.Points = slices.Clip(s.Points)
			st.index[h] = len(st.series)
			st.series = append(st.series, stored)
			st.keys = append(st.keys, h)
			continue
		}
		matchingSeries++
		st.series[i].Points = append(st.series[i].Points, s.Points...)
	}
	st.mu.Unlock()
	return matchingSeries
}

func (st *AggregationStore) Len() int {
	st.mu.RLock()
	l := len(st.series)
	st.mu.RUnlock()
	return l
}
