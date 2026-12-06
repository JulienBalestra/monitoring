package dnslogs

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/datadog"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestLog(t *testing.T, chanSize int) *Collector {
	t.Helper()
	c := NewDnsMasqLog(&collector.Config{
		Host:            "router",
		Tagger:          tagger.NewTagger(),
		CollectInterval: 50 * time.Millisecond,
		MetricsClient:   datadog.NewClient(&datadog.Config{ChanSize: chanSize}),
	}).(*Collector)
	c.pollInterval = 5 * time.Millisecond
	c.stalePolls = 3
	return c
}

func queryLine(at time.Time, domain, ip string) string {
	return fmt.Sprintf("%s dnsmasq[967]: query[A] %s from %s\n", at.Format("Jan _2 15:04:05"), domain, ip)
}

func appendFile(t *testing.T, f, content string) {
	t.Helper()
	fd, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0644)
	require.NoError(t, err)
	_, err = fd.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, fd.Close())
}

func receive(t *testing.T, ch <-chan []byte, n int) []string {
	t.Helper()
	var lines []string
	for i := 0; i < n; i++ {
		select {
		case l := <-ch:
			lines = append(lines, string(l))
		case <-time.After(2 * time.Second):
			t.Fatalf("received %d lines out of %d: %q", i, n, lines)
		}
	}
	return lines
}

func assertNothingReceived(t *testing.T, ch <-chan []byte, d time.Duration) {
	t.Helper()
	select {
	case l := <-ch:
		t.Fatalf("unexpected line: %q", l)
	case <-time.After(d):
	}
}

func TestProcessLineYearRollover(t *testing.T) {
	c := newTestLog(t, 10)
	newYear := time.Date(2027, time.January, 1, 0, 5, 0, 0, time.Local)
	c.now = func() time.Time { return newYear }
	c.startTailing = time.Date(2026, time.December, 31, 23, 0, 0, 0, time.Local)

	for _, line := range []string{
		queryLine(time.Date(2026, time.December, 31, 23, 59, 0, 0, time.Local), "example.com", "192.168.1.10"),
		queryLine(time.Date(2027, time.January, 1, 0, 1, 0, 0, time.Local), "example.com", "192.168.1.11"),
	} {
		// each line is the first one after startTailing
		c.caughtUp = false
		queries := make(map[string]*dnsQuery)
		c.processLine(queries, []byte(line))
		assert.Len(t, queries, 1, line)
	}

	// before startTailing
	c.caughtUp = false
	queries := make(map[string]*dnsQuery)
	c.processLine(queries, []byte(queryLine(time.Date(2026, time.December, 31, 22, 0, 0, 0, time.Local), "example.com", "192.168.1.10")))
	assert.Len(t, queries, 0)
	assert.False(t, c.caughtUp)
}

func TestProcessLineMalformed(t *testing.T) {
	c := newTestLog(t, 10)
	c.caughtUp = true
	for _, line := range []string{
		// "] " before "query["
		"Apr 20 21:35:07 dnsmasq[967] x: query[A api.datadoghq.com from 192.168.1.1\n",
		// ends after the domain
		"Apr 20 21:35:07 dnsmasq[967]: query[A] api.datadoghq.com.example.org from",
		"Apr 20 21:35:07 dnsmasq[967]: query[A] api.datadoghq.com.example.org fr\n",
		"Apr 20 21:35:07 dnsmasq[967]: query[A] api-datadoghq-com-example-org from 192.168.1.1\n",
		"Apr 20 21:35:07 dnsmasq[967]: forwarded api.datadoghq.com to 192.168.1.254\n",
	} {
		queries := make(map[string]*dnsQuery)
		assert.NotPanics(t, func() { c.processLine(queries, []byte(line)) }, line)
		assert.Len(t, queries, 0, line)
	}
	queries := make(map[string]*dnsQuery)
	c.processLine(queries, []byte("Apr 20 21:35:07 dnsmasq[967]: query[AAAA] api.datadoghq.com from 192.168.1.1\r\n"))
	require.Contains(t, queries, key("AAAA", "datadoghq.com", "192.168.1.1"))
}

func TestTailStopsWithPendingLines(t *testing.T) {
	c := newTestLog(t, 10)
	f := filepath.Join(t.TempDir(), "dnsmasq.log")
	appendFile(t, f, queryLine(time.Now(), "example.com", "192.168.1.10")+queryLine(time.Now(), "example.com", "192.168.1.11"))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	// nobody reads the lines
	go func() { done <- c.tail(ctx, make(chan []byte), f, false, &position{}) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("tail is blocked sending a line")
	}
}

func TestTailStaleFileIsNotReadAgain(t *testing.T) {
	c := newTestLog(t, 10)
	f := filepath.Join(t.TempDir(), "dnsmasq.log")
	appendFile(t, f, queryLine(time.Now(), "example.com", "192.168.1.10")+"partial ")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan []byte, 10)
	done := make(chan error)
	go func() { done <- c.tail(ctx, ch, f, false, &position{}) }()
	receive(t, ch, 1)

	// many stale periods: the same file is not read again
	assertNothingReceived(t, ch, 20*c.pollInterval*time.Duration(c.stalePolls))

	// the partial line is sent once complete
	appendFile(t, f, "line\n")
	assert.Equal(t, []string{"partial line\n"}, receive(t, ch, 1))

	// rotated: tail returns to reopen the new file
	require.NoError(t, os.Rename(f, f+".1"))
	appendFile(t, f, queryLine(time.Now(), "example.com", "192.168.1.12"))
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("tail didn't return after the rotation")
	}
	assertNothingReceived(t, ch, 10*time.Millisecond)
}

func TestTailTruncatedFile(t *testing.T) {
	c := newTestLog(t, 10)
	f := filepath.Join(t.TempDir(), "dnsmasq.log")
	appendFile(t, f, queryLine(time.Now(), "example.com", "192.168.1.10"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan []byte, 10)
	done := make(chan error)
	go func() { done <- c.tail(ctx, ch, f, false, &position{}) }()
	receive(t, ch, 1)
	time.Sleep(2 * c.pollInterval)
	require.NoError(t, os.Truncate(f, 0))
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("tail didn't return after the truncation")
	}
}

func TestCollectSubmitsFirstInterval(t *testing.T) {
	c := newTestLog(t, 100)
	f := filepath.Join(t.TempDir(), "dnsmasq.log")
	appendFile(t, f, queryLine(time.Now().Add(-time.Hour), "old.example.com", "192.168.1.9"))
	c.conf.Options[optionLogFacilityKey] = f

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- c.Collect(ctx) }()

	// the collection starts at the end of the file
	time.Sleep(50 * time.Millisecond)
	future := time.Now().Add(2 * time.Second)
	appendFile(t, f, queryLine(future, "www.example.com", "192.168.1.10")+queryLine(future, "api.example.com", "192.168.1.10"))

	select {
	case s := <-c.conf.MetricsClient.ChanSeries:
		assert.Equal(t, dnsmasqQueryMetric, s.Metric)
		assert.Equal(t, 2., s.Points[0][1])
		assert.Contains(t, s.Tags, "domain:example.com")
		assert.Contains(t, s.Tags, "lease:unknown")
	case <-time.After(2 * time.Second):
		t.Fatal("the first interval of the queries wasn't submitted")
	}

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Collect didn't stop")
	}
}

func TestTailResumesTheSameFile(t *testing.T) {
	c := newTestLog(t, 10)
	f := filepath.Join(t.TempDir(), "dnsmasq.log")
	appendFile(t, f, queryLine(time.Now(), "example.com", "192.168.1.10")+queryLine(time.Now(), "example.com", "192.168.1.11")+"par")

	pos := &position{}
	tailUntilCancel := func(expected int) []string {
		ctx, cancel := context.WithCancel(context.Background())
		ch := make(chan []byte, 10)
		done := make(chan error)
		go func() { done <- c.tail(ctx, ch, f, false, pos) }()
		lines := receive(t, ch, expected)
		assertNothingReceived(t, ch, 10*c.pollInterval)
		// like an error: tail returns, then the file is reopened
		cancel()
		require.NoError(t, <-done)
		return lines
	}
	assert.Len(t, tailUntilCancel(2), 2)

	// the sent lines aren't sent again, the partial one is read again
	appendFile(t, f, "tial\n")
	assert.Equal(t, []string{"partial\n"}, tailUntilCancel(1))
	assert.Len(t, tailUntilCancel(0), 0)

	// another file at the same path starts at its beginning
	require.NoError(t, os.Rename(f, f+".1"))
	appendFile(t, f, queryLine(time.Now(), "example.com", "192.168.1.12"))
	assert.Len(t, tailUntilCancel(1), 1)
}

func TestCollectSumsSamplesWithTheSameTags(t *testing.T) {
	c := newTestLog(t, 100)
	f := filepath.Join(t.TempDir(), "dnsmasq.log")
	appendFile(t, f, "")
	c.conf.Options[optionLogFacilityKey] = f

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- c.Collect(ctx) }()
	time.Sleep(50 * time.Millisecond)

	// without lease, both ip addresses have the same tags
	future := time.Now().Add(2 * time.Second)
	appendFile(t, f, queryLine(future, "www.example.com", "fe80::1")+queryLine(future, "www.example.com", "fe80::2")+queryLine(future, "www.example.com", "fe80::2"))

	select {
	case s := <-c.conf.MetricsClient.ChanSeries:
		assert.Equal(t, 3., s.Points[0][1])
		// the collect interval, rounded to the second
		assert.Equal(t, math.Round(c.conf.CollectInterval.Seconds()), s.Interval)
	case <-time.After(2 * time.Second):
		t.Fatal("no series")
	}
	cancel()
	require.NoError(t, <-done)
	assert.Len(t, c.conf.MetricsClient.ChanSeries, 0)
}
