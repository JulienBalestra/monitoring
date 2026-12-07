package metrics

import (
	"math"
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
	mu    *sync.RWMutex
	store map[uint64]*Series
}

func NewAggregationStore() *AggregationStore {
	return &AggregationStore{
		store: make(map[uint64]*Series),
		mu:    &sync.RWMutex{},
	}
}

// Reset with 90% of the previous size
func (st *AggregationStore) Reset() {
	st.mu.Lock()
	st.store = make(map[uint64]*Series, int(math.Round(float64(len(st.store))*0.9)))
	st.mu.Unlock()
}

// GarbageCollect removes the points older than threshold, and the series left without points.
func (st *AggregationStore) GarbageCollect(threshold float64) int {
	gc := 0
	if threshold == 0 {
		return gc
	}
	st.mu.Lock()
	for k, v := range st.store {
		n := 0
		for _, p := range v.Points {
			if p[0] >= threshold {
				n++
			}
		}
		gc += len(v.Points) - n
		switch n {
		case 0:
			delete(st.store, k)
		case len(v.Points):
		default:
			v.Points = filterPoints(v.Points, n, func(p [2]float64) bool { return p[0] >= threshold })
		}
	}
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

func (st *AggregationStore) Series() []Series {
	st.mu.RLock()
	series := make([]Series, 0, len(st.store))
	for _, s := range st.store {
		series = append(series, *s)
	}
	st.mu.RUnlock()
	return series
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
		existing, ok := st.store[h]
		if !ok {
			// a copy, with clipped points: the store never writes in the caller's series nor in its slices,
			// the appends of the next points allocate instead of using the spare capacity
			stored := *s
			stored.Points = slices.Clip(s.Points)
			st.store[h] = &stored
			continue
		}
		matchingSeries++
		existing.Points = append(existing.Points, s.Points...)
	}
	st.mu.Unlock()
	return matchingSeries
}

func (st *AggregationStore) Len() int {
	st.mu.RLock()
	l := len(st.store)
	st.mu.RUnlock()
	return l
}
