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
type point struct {
	value float64
	time  time.Time
}

type Measures struct {
	counter   map[uint64]point
	deviation map[uint64]point
	ch        chan Series

	purge           time.Time
	maxAge          time.Duration
	submittedSeries float64
}

// Count returns the count series between s and newMetric, the next sample of the same series.
func (s *Sample) Count(newMetric *Sample) (*Series, error) {
	series, err := countSeries(s.Value, s.Time, newMetric)
	if err != nil {
		return nil, err
	}
	return &series, nil
}

func countSeries(prevValue float64, prevTime time.Time, newSample *Sample) (Series, error) {
	interval := newSample.Time.Sub(prevTime).Seconds()
	if interval <= 0 {
		return Series{}, fmt.Errorf("invalid interval for %q since %s: %.2f", newSample, prevTime.Format(time.RFC3339), interval)
	}
	metricsValue := newSample.Value - prevValue
	if metricsValue == 0 {
		return Series{}, errCountZero
	}
	// the counter might has been reset
	if metricsValue < 0 {
		return Series{}, errCountNegative
	}
	return newCountSeries(newSample, metricsValue, interval), nil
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
	return &Measures{
		counter:   make(map[uint64]point),
		deviation: make(map[uint64]point),
		ch:        ch,
		purge:     time.Now(),
		maxAge:    maxAge,
	}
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
	for key, p := range m.counter {
		if time.Since(p.time) > m.maxAge {
			delete(m.counter, key)
			counts++
		}
	}
	for key, p := range m.deviation {
		if time.Since(p.time) > m.maxAge {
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
	if ok && newSample.Value == old.value && time.Since(old.time) < maxAge {
		return false
	}
	m.deviation[h] = point{value: newSample.Value, time: newSample.Time}
	m.Gauge(newSample)
	return true
}

// Incr submits the value of newSample as a count: the value is an increment, not a running total like with Count.
// The interval of the count is the time since the previous increment of the series, the first one has no interval.
// A zero value sends nothing, a negative value returns an error.
func (m *Measures) Incr(newSample *Sample) error {
	h := newSample.Hash()
	interval := 0.
	old, ok := m.counter[h]
	if ok {
		interval = newSample.Time.Sub(old.time).Seconds()
		if interval <= 0 {
			return fmt.Errorf("invalid interval for %q since %s: %.2f", newSample, old.time.Format(time.RFC3339), interval)
		}
	}
	if newSample.Value < 0 {
		return errCountNegative
	}
	m.counter[h] = point{value: newSample.Value, time: newSample.Time}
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
	newPoint := point{value: newSample.Value, time: newSample.Time}
	old, ok := m.counter[h]
	if !ok {
		m.counter[h] = newPoint
		return nil
	}
	s, err := countSeries(old.value, old.time, newSample)
	if err == nil {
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
