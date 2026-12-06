package forward

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeSender struct {
	mu       sync.Mutex
	err      error
	payloads []string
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
	r, err := zlib.NewReader(buffer)
	if err != nil {
		return err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.payloads = append(s.payloads, string(b))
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

func (s *fakeSender) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.payloads...)
}

func write(t *testing.T, f *Forwarder, s string) {
	t.Helper()
	n, err := f.Write([]byte(s))
	require.NoError(t, err)
	require.Equal(t, len(s), n)
}

func TestSyncSendsBufferedLogs(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	write(t, f, "a\n")
	write(t, f, "b\n")
	require.NoError(t, f.Sync())
	assert.Equal(t, []string{"a\nb\n"}, sender.sent())

	// nothing buffered, nothing sent
	require.NoError(t, f.Sync())
	assert.Len(t, sender.sent(), 1)
}

func TestFailedSendRequeuesBeforeNewerLogs(t *testing.T) {
	sender := &fakeSender{err: errors.New("unreachable")}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, defaultMaxBufferSize)

	write(t, f, "a\n")
	require.Error(t, f.Sync())
	write(t, f, "b\n")

	sender.setErr(nil)
	require.NoError(t, f.Sync())
	assert.Equal(t, []string{"a\nb\n"}, sender.sent())
}

func TestFailedSendDropsOverMaxBufferSize(t *testing.T) {
	sender := &fakeSender{err: errors.New("unreachable")}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, 10)
	sender.during = func() { write(t, f, "newer-7\n") }

	write(t, f, "older-7\n")
	// 8 bytes failing + 8 newer bytes written during the send > 10: the older batch is dropped
	require.Error(t, f.Sync())
	assert.Equal(t, "newer-7\n", f.buffer.String())
	assert.Equal(t, 8, f.droppedBytes)
}

func TestMaxBufferSizeFitsTheIntakeLimit(t *testing.T) {
	// the Datadog logs intake accepts up to 5MB uncompressed per payload
	assert.Less(t, defaultMaxBufferSize, 5_000_000)
}

func TestSyncAfterContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sender := &fakeSender{}
	f := newForwarder(ctx, sender, defaultFlushThreshold, defaultMaxBufferSize)

	write(t, f, "last words\n")
	require.NoError(t, f.Sync())
	assert.Equal(t, []string{"last words\n"}, sender.sent())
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
	write(t, f, "a\n")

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
	assert.Equal(t, []string{"a\n"}, sender.sent())
}

func TestFailedSendRetriesOnTheNextInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := &fakeSender{err: errors.New("unreachable")}
	f := newForwarder(ctx, sender, 4, defaultMaxBufferSize)
	f.flushInterval = 200 * time.Millisecond
	go f.run()

	write(t, f, "over the threshold\n")
	require.Eventually(t, func() bool { return sender.callCount() == 1 }, 5*time.Second, time.Millisecond)

	// every write asks for an early flush: none is attempted before the next interval
	for i := 0; i < 50; i++ {
		write(t, f, "more\n")
		time.Sleep(time.Millisecond)
	}
	assert.Equal(t, 1, sender.callCount())

	sender.setErr(nil)
	require.Eventually(t, func() bool { return len(sender.sent()) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Contains(t, sender.sent()[0], "over the threshold\nmore\n")
}

func TestWriteDropsWhenBufferIsFull(t *testing.T) {
	sender := &fakeSender{}
	f := newForwarder(context.Background(), sender, defaultFlushThreshold, 10)

	write(t, f, "0123456\n")
	write(t, f, "dropped\n")
	assert.Equal(t, 8, f.buffer.Len())
	assert.Equal(t, 8, f.droppedBytes)

	require.NoError(t, f.Sync())
	assert.Equal(t, []string{"0123456\n"}, sender.sent())
}

func TestWriteOverThresholdFlushesInBackground(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := &fakeSender{}
	f := newForwarder(ctx, sender, 4, defaultMaxBufferSize)
	go f.run()

	write(t, f, "a\n")
	assert.Empty(t, sender.sent())
	write(t, f, "b\n")
	require.Eventually(t, func() bool {
		return len(sender.sent()) == 1
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"a\nb\n"}, sender.sent())
}
