package metrics

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/JulienBalestra/dry/pkg/fnv"
)

const (
	TypeCount = "count"
	TypeGauge = "gauge"

	DefaultMeasureMaxAgeSample = time.Hour * 12

	// hashSeparator separates the hashed fields: "ab"+"c" and "a"+"bc" don't collide.
	// The 0xff byte never appears in UTF-8 strings.
	hashSeparator = 0xff
)

var (
	errCountZero     = errors.New("count value is zero")
	errCountNegative = errors.New("count value is negative")
)

type Series struct {
	Metric string `json:"metric"`
	// Points are [timestamp, value] pairs
	Points   [][2]float64 `json:"points"`
	Type     string       `json:"type,omitempty"`
	Interval float64      `json:"interval,omitempty"`
	Host     string       `json:"host"`
	Tags     []string     `json:"tags,omitempty"`
}

type Sample struct {
	Name  string
	Value float64
	Time  time.Time
	Host  string

	Tags []string
}

// point is what Measures keeps of a Sample between two collections.
// Keeping the whole Sample would retain its name, host and tags for as long as the series lives.
// It has no pointer: the GC doesn't scan the maps of Measures.
type point struct {
	value float64
	// at is the time of the sample, in nanoseconds since Measures.start
	at int64
	// interval is the interval of the last count of the series, in seconds, 0 if none
	interval int32
}

type Measures struct {
	counter   map[uint64]point
	deviation map[uint64]point
	ch        chan Series

	// start is the origin of the times of the points. It has the monotonic clock reading of time.Now():
	// like Time.Sub, the intervals of samples from time.Now() don't change when the wall clock jumps,
	// as on a router syncing it with NTP.
	start           time.Time
	purge           time.Time
	maxAge          time.Duration
	submittedSeries float64
}

// Count returns the count series between s and newMetric, the next sample of the same series.
func (s *Sample) Count(newMetric *Sample) (*Series, error) {
	series, err := countSeries(s.Value, s.Time, newMetric.Time.Sub(s.Time), 0, newMetric)
	if err != nil {
		return nil, err
	}
	return &series, nil
}

// countSeries returns the count series of newSample since the previous sample of the series, of prevValue at prevTime.
// elapsed is the time between the two samples, prevInterval the interval of the last count of the series, 0 if none.
func countSeries(prevValue float64, prevTime time.Time, elapsed time.Duration, prevInterval float64, newSample *Sample) (Series, error) {
	if elapsed <= 0 {
		return Series{}, invalidIntervalError(*newSample, prevTime, elapsed)
	}
	metricsValue := newSample.Value - prevValue
	if metricsValue == 0 {
		return Series{}, errCountZero
	}
	// the counter might has been reset
	if metricsValue < 0 {
		return Series{}, errCountNegative
	}
	return newCountSeries(newSample, metricsValue, countInterval(elapsed, prevInterval)), nil
}

// invalidIntervalError takes the sample by value: formatting a pointer to the caller's sample would make it escape,
// and every sample given to Count and Incr would be allocated on the heap, instead of only the failing ones.
func invalidIntervalError(sample Sample, prevTime time.Time, elapsed time.Duration) error {
	return fmt.Errorf("invalid interval for %q since %s: %.2f", &sample, prevTime.Format(time.RFC3339), elapsed.Seconds())
}

// countInterval returns the interval of a count over elapsed, in seconds: Datadog's resolution.
// Within a second of prevInterval, the interval of the previous count of the series, it is prevInterval:
// collections jitter, and two intervals make two series in the payload, like 9s and 10s for a 10s collector.
func countInterval(elapsed time.Duration, prevInterval float64) float64 {
	interval := math.Round(elapsed.Seconds())
	if prevInterval != 0 && math.Abs(interval-prevInterval) <= 1 {
		return prevInterval
	}
	return interval
}

func newCountSeries(newSample *Sample, value, interval float64) Series {
	return Series{
		Metric: newSample.Name,
		Points: [][2]float64{
			{float64(newSample.Time.Unix()), value},
		},
		Type: TypeCount,
		// Datadog resolution is at the second
		Interval: math.Round(interval),
		Host:     newSample.Host,
		Tags:     newSample.Tags,
	}
}

func (s *Sample) String() string {
	return fmt.Sprintf("%s %.2f %s %s %s %d", s.Name, s.Value, s.Time.Format(time.RFC3339), s.Host, s.Tags, s.Hash())
}

func (s *Sample) Hash() uint64 {
	h := fnv.NewHash()
	h = fnv.AddString(h, s.Name)
	h = fnv.Add(h, hashSeparator)
	h = fnv.AddString(h, s.Host)
	return hashTags(h, s.Tags)
}

// hashTags adds tags to h regardless of their order, without sorting or copying them:
// the tags of a sample are often shared with series already sent to the client, which reads them concurrently.
// Each tag is hashed on its own and the hashes are summed, so duplicated tags still change the result.
// The FNV hash of each tag is mixed first: FNV ends with a XOR of the last byte, so the plain sums of
// {"k:0", "k:3"} and {"k:1", "k:2"} are equal.
func hashTags(h uint64, tags []string) uint64 {
	var sum uint64
	for _, tag := range tags {
		sum += mix64(fnv.AddString(fnv.NewHash(), tag))
	}
	h = fnv.Add(h, hashSeparator)
	return fnv.Add(h, sum)
}

// mix64 is the finalizer of MurmurHash3: each input bit flips about half of the output bits.
func mix64(h uint64) uint64 {
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	h *= 0xc4ceb9fe1a85ec53
	h ^= h >> 33
	return h
}

func NewMeasures(ch chan Series) *Measures {
	return NewMeasuresWithMaxAge(ch, DefaultMeasureMaxAgeSample)
}

func NewMeasuresWithMaxAge(ch chan Series, maxAge time.Duration) *Measures {
	now := time.Now()
	return &Measures{
		counter:   make(map[uint64]point),
		deviation: make(map[uint64]point),
		ch:        ch,
		start:     now,
		purge:     now,
		maxAge:    maxAge,
	}
}

// at returns the time of a point at t.
func (m *Measures) at(t time.Time) int64 {
	return int64(t.Sub(m.start))
}

// time returns the time of a point at at, for the error messages.
func (m *Measures) time(at int64) time.Time {
	return m.start.Add(time.Duration(at))
}

// elapsed returns the time from the point at from to the one at to.
// Like Time.Sub, it saturates instead of overflowing: the times of the points are already saturated.
func elapsed(from, to int64) time.Duration {
	d := to - from
	// the difference overflowed if from and to have different signs, and d hasn't the sign of to
	if (from < 0) != (to < 0) && (d < 0) != (to < 0) {
		if to < 0 {
			return math.MinInt64
		}
		return math.MaxInt64
	}
	return time.Duration(d)
}

func (m *Measures) GetTotalSubmittedSeries() float64 {
	return m.submittedSeries
}

func (m *Measures) Purge() (float64, float64) {
	counts := 0.
	deviations := 0.
	if time.Since(m.purge) < m.maxAge {
		return counts, deviations
	}
	now := m.at(time.Now())
	for key, p := range m.counter {
		if elapsed(p.at, now) > m.maxAge {
			delete(m.counter, key)
			counts++
		}
	}
	for key, p := range m.deviation {
		if elapsed(p.at, now) > m.maxAge {
			delete(m.deviation, key)
			deviations++
		}
	}
	m.purge = time.Now()
	return counts, deviations
}

func (m *Measures) Delete(sample *Sample) {
	h := sample.Hash()
	delete(m.deviation, h)
	delete(m.counter, h)
}

func (m *Measures) submit(s Series) {
	m.submittedSeries++
	m.ch <- s
}

func (m *Measures) Gauge(newSample *Sample) {
	m.submit(Series{
		Metric: newSample.Name,
		Points: [][2]float64{
			{float64(newSample.Time.Unix()), newSample.Value},
		},
		Type: TypeGauge,
		Host: newSample.Host,
		Tags: newSample.Tags,
	})
}

func (m *Measures) GaugeDeviation(newSample *Sample, maxAge time.Duration) bool {
	h := newSample.Hash()
	old, ok := m.deviation[h]
	if ok && newSample.Value == old.value && elapsed(old.at, m.at(time.Now())) < maxAge {
		return false
	}
	m.deviation[h] = point{value: newSample.Value, at: m.at(newSample.Time)}
	m.Gauge(newSample)
	return true
}

// Incr submits the value of newSample as a count: the value is an increment, not a running total like with Count.
// The interval of the count is the time since the previous increment of the series, the first one has no interval.
// A zero value sends nothing, a negative value returns an error.
func (m *Measures) Incr(newSample *Sample) error {
	h := newSample.Hash()
	at := m.at(newSample.Time)
	interval := 0.
	old, ok := m.counter[h]
	if ok {
		d := elapsed(old.at, at)
		if d <= 0 {
			return invalidIntervalError(*newSample, m.time(old.at), d)
		}
		interval = countInterval(d, float64(old.interval))
	}
	if newSample.Value < 0 {
		return errCountNegative
	}
	m.counter[h] = point{value: newSample.Value, at: at, interval: int32(interval)}
	if newSample.Value == 0 {
		return nil
	}
	m.submit(newCountSeries(newSample, newSample.Value, interval))
	return nil
}

// IncrWithInterval submits the value of newSample as a count over interval, the window the value was counted in,
// like the queries logged during a collection. Unlike Incr, it keeps no state for the series.
// A zero value sends nothing, a negative value returns an error.
func (m *Measures) IncrWithInterval(newSample *Sample, interval time.Duration) error {
	if newSample.Value < 0 {
		return errCountNegative
	}
	if newSample.Value == 0 {
		return nil
	}
	m.submit(newCountSeries(newSample, newSample.Value, interval.Seconds()))
	return nil
}

func (m *Measures) Count(newSample *Sample) error {
	return m.count(newSample, false)
}

func (m *Measures) CountWithNegativeReset(newSample *Sample) error {
	return m.count(newSample, true)
}

func (m *Measures) count(newSample *Sample, resetNegative bool) error {
	h := newSample.Hash()
	at := m.at(newSample.Time)
	old, ok := m.counter[h]
	if !ok {
		m.counter[h] = point{value: newSample.Value, at: at}
		return nil
	}
	// a zero or reset count keeps the interval of the last count
	newPoint := point{value: newSample.Value, at: at, interval: old.interval}
	s, err := countSeries(old.value, m.time(old.at), elapsed(old.at, at), float64(old.interval), newSample)
	if err == nil {
		newPoint.interval = int32(s.Interval)
		m.counter[h] = newPoint
		m.submit(s)
		return nil
	}
	if IsCountZero(err) || (resetNegative && IsCountNegative(err)) {
		m.counter[h] = newPoint
		return nil
	}
	return err
}

func IsCountZero(err error) bool {
	return err == errCountZero
}

func IsCountNegative(err error) bool {
	return err == errCountNegative
}

func BoolToFloat(b bool) float64 {
	if b {
		return 1.
	}
	return 0.
}
