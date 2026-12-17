package forward

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeSender struct {
	mu  sync.Mutex
	err error
	// failOn returns the error of a call, numbered from 1, when it's not nil
	failOn func(call int) error
	// requests holds the logs of each successful request
	requests [][]string
	calls    int

	// during runs while the logs are being sent
	during func()
}

func (s *fakeSender) SendLogs(ctx context.Context, buffer *bytes.Buffer) error {
	if s.during != nil {
		s.during()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.err != nil {
		return s.err
	}
	if s.failOn != nil {
		if err := s.failOn(s.calls); err != nil {
			return err
		}
	}
	r, err := zlib.NewReader(buffer)
	if err != nil {
		return err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var logs []json.RawMessage
	err = json.Unmarshal(b, &logs)
	if err != nil {
		return err
	}
	request := make([]string, 0, len(logs))
	for _, l := range logs {
		request = append(request, string(l))
	}
	s.requests = append(s.requests, request)
	return nil
}

func (s *fakeSender) setErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *fakeSender) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// sent returns the logs of the successful requests, in order.
func (s *fakeSender) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var logs []string
	for _, r := range s.requests {
		logs = append(logs, r...)
	}
	return logs
}

// requestSizes returns the number of logs of each successful request.
func (s *fakeSender) requestSizes() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sizes []int
	for _, r := range s.requests {
		sizes = append(sizes, len(r))
	}
	return sizes
}

type permanentError struct{}

func (permanentError) Error() string   { return "status code: 403" }
func (permanentError) Permanent() bool { return true }

// entry is the JSON object of a log: lines of the same length for short names.
func entry(name string) string {
	return `{"m":"` + name + `"}`
}

// writeLog writes the line of entry(name).
func writeLog(t *testing.T, f *Forwarder, name string) {
	t.Helper()
	write(t, f, entry(name)+"\n")
}

func write(t *testing.T, f *Forwarder, s string) {
	t.Helper()
	n, err := f.Write([]byte(s))
	require.NoError(t, err)
	require.Equal(t, len(s), n)
}

// entries returns entry(name) for the names.
func entries(names ...string) []string {
	e := make([]string, 0, len(names))
	for _, n := range names {
		e = append(e, entry(n))
	}
	return e
}

// writeLogs writes n logs named by their index, and returns their entries.
func writeLogs(t *testing.T, f *Forwarder, n int) []string {
	t.Helper()
	e := make([]string, 0, n)
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("%04d", i)
		writeLog(t, f, name)
		e = append(e, entry(name))
	}
	return e
}

func TestSyncSendsBufferedLogs(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	writeLog(t, f, "a")
	writeLog(t, f, "b")
	require.NoError(t, f.Sync())
	assert.Equal(t, [][]string{entries("a", "b")}, sender.requests)

	// nothing buffered, nothing sent
	require.NoError(t, f.Sync())
	assert.Equal(t, 1, sender.callCount())
}

func TestFailedSendRequeuesBeforeNewerLogs(t *testing.T) {
	sender := &fakeSender{err: errors.New("unreachable")}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	writeLog(t, f, "a")
	require.Error(t, f.Sync())
	writeLog(t, f, "b")

	sender.setErr(nil)
	require.NoError(t, f.Sync())
	assert.Equal(t, entries("a", "b"), sender.sent())
}

func TestFailedSendTrimsTheOldestLines(t *testing.T) {
	sender := &fakeSender{err: errors.New("unreachable")}
	line := len(entry("0")) + 1
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, 3*line)
	var once sync.Once
	sender.during = func() {
		once.Do(func() {
			writeLog(t, f, "2")
			writeLog(t, f, "3")
		})
	}

	writeLog(t, f, "0")
	writeLog(t, f, "1")
	// 2 lines failing + 2 newer lines written during the send > 3 lines: only the oldest line is dropped
	require.Error(t, f.Sync())
	assert.Equal(t, line, f.droppedBytes)

	sender.setErr(nil)
	require.NoError(t, f.Sync())
	assert.Equal(t, entries("1", "2", "3"), sender.sent())
}

func TestWriteEvictsTheOldestLines(t *testing.T) {
	sender := &fakeSender{}
	line := len(entry("0")) + 1
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, 3*line)

	writeLog(t, f, "0")
	writeLog(t, f, "1")
	writeLog(t, f, "2")
	writeLog(t, f, "3")
	assert.Equal(t, 3*line, len(f.buffer))
	assert.Equal(t, line, f.droppedBytes)

	// a line bigger than the buffer is dropped alone
	write(t, f, strings.Repeat("x", 4*line))
	assert.Equal(t, 3*line, len(f.buffer))
	assert.Equal(t, 5*line, f.droppedBytes)

	require.NoError(t, f.Sync())
	assert.Equal(t, entries("1", "2", "3"), sender.sent())
}

func TestWriteEvictsAnEighthOfTheBuffer(t *testing.T) {
	sender := &fakeSender{}
	line := len(entry("0000")) + 1
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, 10*line)

	e := writeLogs(t, f, 10)
	assert.Zero(t, f.droppedBytes)
	// a single line makes room for 10*line/8 bytes: up to the end of the 2nd line
	writeLog(t, f, "next")
	assert.Equal(t, 2*line, f.droppedBytes)

	require.NoError(t, f.Sync())
	assert.Equal(t, append(e[2:], entry("next")), sender.sent())
}

func TestDropOldestLines(t *testing.T) {
	for _, tc := range []struct {
		in      string
		n       int
		out     string
		dropped int
	}{
		{in: "a\nb\n", n: 0, out: "a\nb\n"},
		{in: "a\nb\n", n: -1, out: "a\nb\n"},
		{in: "a\nb\n", n: 1, out: "b\n", dropped: 2},
		{in: "a\nb\n", n: 2, out: "b\n", dropped: 2},
		{in: "a\nb\n", n: 3, out: "", dropped: 4},
		{in: "a\nb\n", n: 10, out: "", dropped: 4},
		{in: "a\nb", n: 3, out: "", dropped: 3},
	} {
		b, dropped := dropOldestLines([]byte(tc.in), tc.n)
		assert.Equal(t, tc.out, string(b), "%q %d", tc.in, tc.n)
		assert.Equal(t, tc.dropped, dropped, "%q %d", tc.in, tc.n)
	}
}

func TestMaxBufferSizeFitsTheIntakeLimit(t *testing.T) {
	// the Datadog logs intake accepts up to 5MB of uncompressed JSON per request
	assert.Less(t, maxRequestSize, 5_000_000)
	// a full buffer fits in a request: the commas replace the newlines, between the brackets
	assert.LessOrEqual(t, defaultMaxBufferSize+2, maxRequestSize)
}

func TestSyncAfterContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sender := &fakeSender{}
	f := newForwarder(ctx, sender, defaultFlushThreshold, defaultMaxBufferSize)

	writeLog(t, f, "last words")
	require.NoError(t, f.Sync())
	assert.Equal(t, entries("last words"), sender.sent())
}

// firstFailsSender blocks its first send until released, fails it, then sends normally.
type firstFailsSender struct {
	fakeSender
	entered, release chan struct{}
	once             sync.Once
}

func (s *firstFailsSender) SendLogs(ctx context.Context, buffer *bytes.Buffer) error {
	first := false
	s.once.Do(func() { first = true })
	if first {
		close(s.entered)
		<-s.release
		return errors.New("unreachable")
	}
	return s.fakeSender.SendLogs(ctx, buffer)
}

func TestSyncWaitsForInFlightSend(t *testing.T) {
	sender := &firstFailsSender{entered: make(chan struct{}), release: make(chan struct{})}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)
	writeLog(t, f, "a")

	inFlight := make(chan error)
	go func() { inFlight <- f.Sync() }()
	<-sender.entered

	final := make(chan error)
	go func() { final <- f.Sync() }()
	select {
	case <-final:
		t.Fatal("Sync returned while a send was in flight")
	case <-time.After(50 * time.Millisecond):
	}

	// the in-flight send fails: the final Sync sends its requeued logs
	close(sender.release)
	require.Error(t, <-inFlight)
	require.NoError(t, <-final)
	assert.Equal(t, entries("a"), sender.sent())
}

func TestFailedSendRetriesOnTheNextInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := &fakeSender{err: errors.New("unreachable")}
	f := newForwarder(ctx, sender, 4, defaultMaxBufferSize)
	f.flushInterval = 200 * time.Millisecond
	go f.run()

	writeLog(t, f, "over the threshold")
	require.Eventually(t, func() bool { return sender.callCount() == 1 }, 5*time.Second, time.Millisecond)

	// every write asks for an early flush: none is attempted before the next interval
	for i := 0; i < 50; i++ {
		writeLog(t, f, "more")
		time.Sleep(time.Millisecond)
	}
	assert.Equal(t, 1, sender.callCount())

	sender.setErr(nil)
	require.Eventually(t, func() bool { return len(sender.sent()) >= 2 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, entries("over the threshold", "more"), sender.sent()[:2])
}

func TestWriteOverThresholdFlushesInBackground(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := &fakeSender{}
	f := newForwarder(ctx, sender, 2*(len(entry("a"))+1), defaultMaxBufferSize)
	go f.run()

	writeLog(t, f, "a")
	assert.Empty(t, sender.sent())
	writeLog(t, f, "b")
	require.Eventually(t, func() bool {
		return len(sender.sent()) == 2
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, entries("a", "b"), sender.sent())
}

func TestSendsAtMost1000LogsPerRequest(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	e := writeLogs(t, f, 2500)
	require.NoError(t, f.Sync())
	assert.Equal(t, []int{1000, 1000, 500}, sender.requestSizes())
	assert.Equal(t, e, sender.sent())
}

func TestSendsAtMostMaxRequestSizePerRequest(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, 2*maxRequestSize)

	big := entry(strings.Repeat("x", maxRequestSize/2))
	write(t, f, big+"\n")
	write(t, f, big+"\n")
	writeLog(t, f, "small")
	require.NoError(t, f.Sync())
	assert.Equal(t, []int{1, 2}, sender.requestSizes())
}

func TestFailedRequestRequeuesOnlyTheUnsentLogs(t *testing.T) {
	sender := &fakeSender{failOn: func(call int) error {
		if call == 2 {
			return errors.New("unreachable")
		}
		return nil
	}}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	e := writeLogs(t, f, 2500)
	require.Error(t, f.Sync())
	assert.Equal(t, []int{1000}, sender.requestSizes())
	assert.Zero(t, f.droppedBytes)

	require.NoError(t, f.Sync())
	assert.Equal(t, []int{1000, 1000, 500}, sender.requestSizes())
	assert.Equal(t, e, sender.sent())
}

func TestPermanentErrorDropsTheLogs(t *testing.T) {
	sender := &fakeSender{err: fmt.Errorf("failed to send logs: %w", permanentError{})}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	writeLog(t, f, "a")
	writeLog(t, f, "b")
	err := f.Sync()
	require.Error(t, err)
	assert.True(t, isPermanent(err))
	assert.Empty(t, f.buffer)
	assert.Equal(t, 2*(len(entry("a"))+1), f.droppedBytes)

	sender.setErr(nil)
	writeLog(t, f, "c")
	require.NoError(t, f.Sync())
	assert.Equal(t, entries("c"), sender.sent())
}

func TestPermanentErrorDropsOnlyTheRejectedRequest(t *testing.T) {
	sender := &fakeSender{failOn: func(call int) error {
		if call == 2 {
			return permanentError{}
		}
		return nil
	}}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	e := writeLogs(t, f, 2500)
	require.Error(t, f.Sync())
	assert.Equal(t, 1000*(len(e[0])+1), f.droppedBytes)
	assert.Equal(t, 500*(len(e[0])+1), len(f.buffer))

	// the requests after the rejected one are sent by the next flush
	require.NoError(t, f.Sync())
	assert.Equal(t, append(e[:1000:1000], e[2000:]...), sender.sent())
}

func TestFailedSendDropsTheBatchWhenNewerLogsWereEvicted(t *testing.T) {
	sender := &fakeSender{err: errors.New("unreachable")}
	line := len(entry("0000")) + 1
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, 16*line)
	var newer []string
	var once sync.Once
	sender.during = func() {
		// 17 lines while the batch is in flight: Write evicts the oldest of them
		once.Do(func() {
			for i := 16; i <= 32; i++ {
				name := fmt.Sprintf("%04d", i)
				writeLog(t, f, name)
				newer = append(newer, entry(name))
			}
		})
	}

	writeLogs(t, f, 16)
	require.Error(t, f.Sync())
	// the batch is older than the evicted lines: none of it is kept
	assert.Equal(t, 16*line+2*line, f.droppedBytes)

	sender.setErr(nil)
	require.NoError(t, f.Sync())
	assert.Equal(t, newer[2:], sender.sent())
}

func TestIsPermanent(t *testing.T) {
	assert.True(t, isPermanent(permanentError{}))
	assert.True(t, isPermanent(fmt.Errorf("wrapped: %w", permanentError{})))
	assert.False(t, isPermanent(errors.New("unreachable")))
	assert.False(t, isPermanent(context.DeadlineExceeded))
}

func TestLinesWhichArentJSONObjects(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	write(t, f, "plain \"text\" \xff\n")
	write(t, f, "\n")
	writeLog(t, f, "a")
	write(t, f, "no newline at the end")
	require.NoError(t, f.Sync())

	sent := sender.sent()
	require.Len(t, sent, 3)
	var plain messageEntry
	require.NoError(t, json.Unmarshal([]byte(sent[0]), &plain))
	assert.Equal(t, "plain \"text\" \uFFFD", plain.Message)
	assert.Equal(t, entry("a"), sent[1])
	assert.JSONEq(t, `{"message":"no newline at the end"}`, sent[2])
}

func TestInvalidJSONObjectsAreWrapped(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	write(t, f, "{level=info msg=x}\n")
	write(t, f, "<a & b>\n")
	writeLog(t, f, "a")
	require.NoError(t, f.Sync())
	// the HTML characters aren't escaped
	assert.Equal(t, []string{`{"message":"{level=info msg=x}"}`, `{"message":"<a & b>"}`, entry("a")}, sender.sent())
}

func TestLineTooBigForARequestOnceWrappedIsDropped(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	// each control character takes 6 bytes once escaped: about 6MB of JSON
	big := strings.Repeat("\x01", 1<<20) + "\n"
	write(t, f, big)
	writeLog(t, f, "a")
	require.NoError(t, f.Sync())
	assert.Equal(t, entries("a"), sender.sent())
	assert.Equal(t, len(big), f.droppedBytes)
}

func TestOnlyEmptyLinesSendNothing(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	write(t, f, "\n\n")
	require.NoError(t, f.Sync())
	assert.Zero(t, sender.callCount())
	assert.Empty(t, f.buffer)
}

// The requests reuse the zlib writer and the JSON buffer, with big entries written apart.
func TestCompressRequestReusesItsBuffers(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	big := entry(strings.Repeat("y", 2*encodeFlushSize))
	for i := 0; i < 3; i++ {
		writeLog(t, f, "before")
		write(t, f, big+"\n")
		writeLog(t, f, "after")
		require.NoError(t, f.Sync())
	}
	assert.Equal(t, []int{3, 3, 3}, sender.requestSizes())
	for i := 0; i < 3; i++ {
		assert.Equal(t, []string{entry("before"), big, entry("after")}, sender.requests[i])
	}
	assert.LessOrEqual(t, cap(f.encBuf), 2*encodeFlushSize)
	assert.Positive(t, f.lastPayloadSize)
}
