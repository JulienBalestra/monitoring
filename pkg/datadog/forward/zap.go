package forward

import (
	"bytes"
	"compress/zlib"
	"context"
	"net/url"
	"sync"
	"time"

	"go.uber.org/zap"
)

const (
	DatadogZapScheme = "datadog"
	DatadogZapOutput = DatadogZapScheme + "://zap"

	defaultFlushInterval  = time.Minute
	defaultFlushThreshold = 1 << 20 // flush before the interval once the buffer reaches 1MB
	// drop logs beyond 4MB when Datadog can't be reached: a batch stays under
	// the 5MB uncompressed payload limit of the Datadog logs intake
	defaultMaxBufferSize = 4 << 20
	sendTimeout          = 45 * time.Second

	// the default level is about 3.5 times cheaper than zlib.BestCompression on JSON, for slightly bigger payloads
	compressionLevel = zlib.DefaultCompression
)

// LogsSender sends a zlib compressed buffer of logs to Datadog, *datadog.Client implements it.
type LogsSender interface {
	SendLogs(ctx context.Context, buffer *bytes.Buffer) error
}

// Forwarder is a zap.Sink buffering the logs and sending them to Datadog in the background.
type Forwarder struct {
	// mu protects buffer, spare and droppedBytes
	mu     sync.Mutex
	buffer *bytes.Buffer
	// spare is the buffer of the last sent batch, reused for the next one
	spare        *bytes.Buffer
	droppedBytes int

	// sendMu serializes the flushes: Sync waits for an in-flight send, and for the logs it requeues.
	// Never log with zap while holding it: zap calls Sync while holding its sink lock.
	sendMu sync.Mutex
	// zw is reused by the sends, protected by sendMu: a zlib writer allocates about 800KB
	zw *zlib.Writer

	sender LogsSender
	ctx    context.Context
	flushC chan struct{}

	flushInterval  time.Duration
	flushThreshold int
	maxBufferSize  int
}

// NewDatadogForwarder returns a zap sink factory to register with zap.RegisterSink(DatadogZapScheme, ...).
// Each sink sends its logs every minute, or sooner when 1MB is buffered, until ctx is done.
// Sync sends the remaining logs, even after ctx is done.
func NewDatadogForwarder(ctx context.Context, sender LogsSender) func(*url.URL) (zap.Sink, error) {
	return func(_ *url.URL) (zap.Sink, error) {
		f := newForwarder(ctx, sender, defaultFlushThreshold, defaultMaxBufferSize)
		go f.run()
		return f, nil
	}
}

func newForwarder(ctx context.Context, sender LogsSender, flushThreshold, maxBufferSize int) *Forwarder {
	return &Forwarder{
		buffer:         &bytes.Buffer{},
		sender:         sender,
		ctx:            ctx,
		flushC:         make(chan struct{}, 1),
		flushInterval:  defaultFlushInterval,
		flushThreshold: flushThreshold,
		maxBufferSize:  maxBufferSize,
	}
}

// Write buffers p. It never sends: zap calls it while holding the sink lock,
// and sending from there deadlocks as soon as anything logs during the send.
func (f *Forwarder) Write(p []byte) (int, error) {
	f.mu.Lock()
	if f.buffer.Len()+len(p) > f.maxBufferSize {
		f.droppedBytes += len(p)
		f.mu.Unlock()
		f.requestFlush()
		return len(p), nil
	}
	_, _ = f.buffer.Write(p)
	full := f.buffer.Len() >= f.flushThreshold
	f.mu.Unlock()
	if full {
		f.requestFlush()
	}
	return len(p), nil
}

// Sync sends the buffered logs, zap calls it on Logger.Sync() and before panic/fatal exits.
// It waits for an in-flight send, and doesn't depend on the forwarder context.
func (f *Forwarder) Sync() error {
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	return f.flush(ctx)
}

func (f *Forwarder) Close() error {
	return f.Sync()
}

func (f *Forwarder) requestFlush() {
	select {
	case f.flushC <- struct{}{}:
	default:
	}
}

func (f *Forwarder) run() {
	ticker := time.NewTicker(f.flushInterval)
	defer ticker.Stop()
	backoff := false
	for {
		// after a failed send, only retry on the next tick:
		// the early flush requests would retry as fast as logs are written
		flushC := f.flushC
		if backoff {
			flushC = nil
		}
		select {
		case <-f.ctx.Done():
			return
		case <-ticker.C:
		case <-flushC:
		}
		ctx, cancel := context.WithTimeout(f.ctx, sendTimeout)
		err := f.flush(ctx)
		cancel()
		backoff = err != nil
		if err != nil {
			if f.ctx.Err() == nil {
				zap.L().Error("failed to forward logs to Datadog, retrying on the next interval",
					zap.Error(err), zap.Duration("interval", f.flushInterval))
			}
			continue
		}
		f.mu.Lock()
		dropped := f.droppedBytes
		f.droppedBytes = 0
		f.mu.Unlock()
		if dropped > 0 {
			zap.L().Warn("dropped logs while the buffer to Datadog was full", zap.Int("droppedBytes", dropped))
		}
	}
}

// flush sends the buffered logs. On failure they are buffered again, before the newer ones,
// unless that exceeds the maximum buffer size: then they are dropped.
func (f *Forwarder) flush(ctx context.Context) error {
	f.sendMu.Lock()
	defer f.sendMu.Unlock()

	f.mu.Lock()
	if f.buffer.Len() == 0 {
		f.mu.Unlock()
		return nil
	}
	batch := f.buffer
	f.buffer = f.spare
	f.spare = nil
	if f.buffer == nil {
		f.buffer = &bytes.Buffer{}
	}
	f.mu.Unlock()

	err := f.send(ctx, batch.Bytes())

	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		f.keepSpare(batch)
		return nil
	}
	if batch.Len()+f.buffer.Len() > f.maxBufferSize {
		f.droppedBytes += batch.Len()
		f.keepSpare(batch)
		return err
	}
	// requeue the batch before the newer logs
	_, _ = batch.Write(f.buffer.Bytes())
	f.keepSpare(f.buffer)
	f.buffer = batch
	return err
}

// keepSpare keeps b to buffer the next batch, unless it grew past twice the flush threshold during an outage.
// f.mu must be held.
func (f *Forwarder) keepSpare(b *bytes.Buffer) {
	if b.Cap() > 2*f.flushThreshold {
		return
	}
	b.Reset()
	f.spare = b
}

// send compresses and sends batch, f.sendMu must be held.
func (f *Forwarder) send(ctx context.Context, batch []byte) error {
	// a new buffer for each request: the HTTP transport may still read the body after the response
	zb := bytes.NewBuffer(make([]byte, 0, len(batch)/4))
	if f.zw == nil {
		w, err := zlib.NewWriterLevel(zb, compressionLevel)
		if err != nil {
			return err
		}
		f.zw = w
	} else {
		f.zw.Reset(zb)
	}
	_, err := f.zw.Write(batch)
	if err != nil {
		return err
	}
	err = f.zw.Close()
	if err != nil {
		return err
	}
	return f.sender.SendLogs(ctx, zb)
}
