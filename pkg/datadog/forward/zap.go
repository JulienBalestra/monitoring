package forward

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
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
	// keep up to the newest 4MB of logs when Datadog can't be reached
	defaultMaxBufferSize = 4 << 20
	// sendTimeout bounds a whole flush, which can take several requests:
	// each request is also bounded by the timeout of the sender, 15s for *datadog.Client
	sendTimeout = 45 * time.Second

	// the limits of a request to the Datadog logs intake: 1000 logs, and 5MB of uncompressed JSON
	maxLogsPerRequest = 1000
	maxRequestSize    = 4_500_000

	// encodeFlushSize is the size of JSON buffered before writing it to the compressor:
	// big enough to make few calls to zlib, small enough to keep encBuf small on routers.
	encodeFlushSize = 32 << 10

	// the default level is about 3.5 times cheaper than zlib.BestCompression on JSON, for slightly bigger payloads
	compressionLevel = zlib.DefaultCompression
)

// LogsSender sends a zlib compressed JSON array of logs to Datadog, *datadog.Client implements it.
// The forwarder drops the logs of a request failing with an error that has a Permanent() bool method
// returning true, like the errors of *datadog.Client for a bad request or invalid keys: retrying can't fix them.
type LogsSender interface {
	SendLogs(ctx context.Context, buffer *bytes.Buffer) error
}

// Forwarder is a zap.Sink buffering the logs and sending them to Datadog in the background.
type Forwarder struct {
	// mu protects buffer, spare, droppedBytes and evictions
	mu sync.Mutex
	// buffer holds the lines written by zap, oldest first
	buffer []byte
	// spare is the buffer of the last sent batch, reused for the next one
	spare        []byte
	droppedBytes int
	// evictions counts the times Write evicted the oldest lines of buffer:
	// a flush knows whether it happened during its send, to newer logs than its batch
	evictions int

	// sendMu serializes the flushes: Sync waits for an in-flight send, and for the logs it requeues.
	// Never log with zap while holding it: zap calls Sync while holding its sink lock.
	sendMu sync.Mutex
	// zw is reused by the sends, protected by sendMu: a zlib writer allocates about 800KB
	zw *zlib.Writer
	// encBuf holds the JSON of a request before its compression, protected by sendMu
	encBuf []byte
	// lastPayloadSize is the size of the last compressed request, to size the next buffer, protected by sendMu
	lastPayloadSize int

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
// The lines are sent as JSON objects: use the JSON encoder, the other lines are sent as the message of one.
func NewDatadogForwarder(ctx context.Context, sender LogsSender) func(*url.URL) (zap.Sink, error) {
	return func(_ *url.URL) (zap.Sink, error) {
		f := newForwarder(ctx, sender, defaultFlushThreshold, defaultMaxBufferSize)
		go f.run()
		return f, nil
	}
}

func newForwarder(ctx context.Context, sender LogsSender, flushThreshold, maxBufferSize int) *Forwarder {
	return &Forwarder{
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
// Once the buffer is full, the oldest lines make room for p.
func (f *Forwarder) Write(p []byte) (int, error) {
	f.mu.Lock()
	full := len(f.buffer)+len(p) > f.maxBufferSize
	if full {
		if len(p) > f.maxBufferSize {
			f.droppedBytes += len(p)
			f.mu.Unlock()
			f.requestFlush()
			return len(p), nil
		}
		// at least an eighth of the buffer at once: one copy of the buffer every maxBufferSize/8 written
		var dropped int
		f.buffer, dropped = dropOldestLines(f.buffer, max(len(f.buffer)+len(p)-f.maxBufferSize, f.maxBufferSize/8))
		f.droppedBytes += dropped
		f.evictions++
	}
	f.buffer = append(f.buffer, p...)
	full = full || len(f.buffer) >= f.flushThreshold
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
			switch {
			case isPermanent(err):
				zap.L().Error("Datadog rejected logs, dropping them, retrying the others on the next interval",
					zap.Error(err), zap.Duration("interval", f.flushInterval))
			case f.ctx.Err() == nil:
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
			zap.L().Warn("dropped logs before they reached Datadog", zap.Int("droppedBytes", dropped))
		}
	}
}

// isPermanent reports whether err has a Permanent() bool method reporting that retrying can't fix it.
func isPermanent(err error) bool {
	var p interface{ Permanent() bool }
	return errors.As(err, &p) && p.Permanent()
}

// flush sends the buffered logs. On failure, the unsent ones are buffered again, before the newer ones,
// without the oldest lines beyond the maximum buffer size. The logs Datadog rejects for good are dropped.
func (f *Forwarder) flush(ctx context.Context) error {
	f.sendMu.Lock()
	defer f.sendMu.Unlock()

	f.mu.Lock()
	if len(f.buffer) == 0 {
		f.mu.Unlock()
		return nil
	}
	batch := f.buffer
	f.buffer = f.spare[:0]
	f.spare = nil
	evictions := f.evictions
	f.mu.Unlock()

	done, dropped, err := f.send(ctx, batch)

	f.mu.Lock()
	defer f.mu.Unlock()
	f.droppedBytes += dropped
	if err == nil {
		f.keepSpare(batch)
		return nil
	}
	batch = dropFront(batch, done)
	var trimmed int
	if f.evictions != evictions {
		// Write evicted newer logs during the send: the older ones of the batch go too
		trimmed, batch = len(batch), batch[:0]
	} else {
		batch, trimmed = dropOldestLines(batch, len(batch)+len(f.buffer)-f.maxBufferSize)
	}
	f.droppedBytes += trimmed
	// requeue the batch before the newer logs
	batch = append(batch, f.buffer...)
	f.keepSpare(f.buffer)
	f.buffer = batch
	return err
}

// keepSpare keeps b to buffer the next batch, unless it grew past twice the flush threshold during an outage.
// f.mu must be held.
func (f *Forwarder) keepSpare(b []byte) {
	if cap(b) > 2*f.flushThreshold {
		return
	}
	f.spare = b[:0]
}

// dropOldestLines removes at least n bytes from the front of b, up to the end of a line,
// and returns b with the number of bytes removed. Without a newline after the n-th byte, it removes everything.
func dropOldestLines(b []byte, n int) ([]byte, int) {
	if n <= 0 {
		return b, 0
	}
	if n >= len(b) {
		return b[:0], len(b)
	}
	i := bytes.IndexByte(b[n-1:], '\n')
	if i < 0 {
		return b[:0], len(b)
	}
	n += i
	return dropFront(b, n), n
}

// dropFront removes the first n bytes of b by moving the others to its front: b keeps its capacity.
func dropFront(b []byte, n int) []byte {
	return b[:copy(b, b[n:])]
}

// send sends batch in requests of at most maxLogsPerRequest logs. It returns the number of bytes of batch
// done with, sent or dropped, and the number of bytes dropped: the lines too big for a request,
// and the request Datadog rejected for good. After a failed request, the next ones wait for the next flush.
// f.sendMu must be held.
func (f *Forwarder) send(ctx context.Context, batch []byte) (int, int, error) {
	done, dropped := 0, 0
	for done < len(batch) {
		zb, n, skipped, err := f.compressRequest(batch[done:])
		if err != nil {
			return done, dropped, err
		}
		if zb != nil {
			err = f.sender.SendLogs(ctx, zb)
			if isPermanent(err) {
				// retrying can't fix this request
				return done + n, dropped + n, err
			}
			if err != nil {
				return done, dropped, err
			}
		}
		done += n
		dropped += skipped
	}
	return done, dropped, nil
}

// messageEntry is the JSON object sent for a line which isn't one.
type messageEntry struct {
	Message string `json:"message"`
}

// isJSONObject reports whether line is a JSON object, like the lines of the zap JSON encoder.
func isJSONObject(line []byte) bool {
	return line[0] == '{' && line[len(line)-1] == '}' && json.Valid(line)
}

// wrapLine returns the JSON object with line as message, without escaping the HTML characters:
// the size of the line stays close to its own.
func wrapLine(line []byte) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(messageEntry{Message: string(line)})
	if err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

// compressRequest compresses the first lines of batch as a JSON array, up to maxLogsPerRequest logs
// or maxRequestSize bytes of JSON. It returns the request, the number of bytes of batch it covers,
// and the number of bytes of the lines it skipped because their JSON doesn't fit in a request.
// A line which isn't a JSON object is sent as the message of one. The empty lines are skipped:
// the request is nil when it has no log. The JSON is written to the compressor every encodeFlushSize.
// f.sendMu must be held.
func (f *Forwarder) compressRequest(batch []byte) (*bytes.Buffer, int, int, error) {
	// a new buffer for each request: the HTTP transport may still read the body after the response
	zb := bytes.NewBuffer(make([]byte, 0, f.lastPayloadSize+f.lastPayloadSize/4))
	if f.zw == nil {
		w, err := zlib.NewWriterLevel(zb, compressionLevel)
		if err != nil {
			return nil, 0, 0, err
		}
		f.zw = w
	} else {
		f.zw.Reset(zb)
	}
	b := append(f.encBuf[:0], '[')
	// size counts the brackets, the entries and the commas between them
	size, logs, consumed, skipped := 2, 0, 0, 0
	for consumed < len(batch) && logs < maxLogsPerRequest {
		line, n := batch[consumed:], len(batch)-consumed
		if i := bytes.IndexByte(line, '\n'); i >= 0 {
			line, n = line[:i], i+1
		}
		if len(line) == 0 {
			consumed += n
			continue
		}
		entry := line
		if !isJSONObject(line) {
			var err error
			entry, err = wrapLine(line)
			if err != nil {
				return nil, 0, 0, err
			}
		}
		if 2+len(entry) > maxRequestSize {
			// even alone: a line made bigger by its escaping, or a buffer bigger than a request
			consumed += n
			skipped += n
			continue
		}
		if logs > 0 {
			if size+1+len(entry) > maxRequestSize {
				break
			}
			b = append(b, ',')
			size++
		}
		size += len(entry)
		logs++
		consumed += n
		if len(b)+len(entry) < encodeFlushSize {
			b = append(b, entry...)
			continue
		}
		// a big entry is written as is, after the buffered JSON
		_, err := f.zw.Write(b)
		if err != nil {
			return nil, 0, 0, err
		}
		b = b[:0]
		_, err = f.zw.Write(entry)
		if err != nil {
			return nil, 0, 0, err
		}
	}
	f.encBuf = b[:0]
	if logs == 0 {
		return nil, consumed, skipped, nil
	}
	b = append(b, ']')
	_, err := f.zw.Write(b)
	if err != nil {
		return nil, 0, 0, err
	}
	err = f.zw.Close()
	if err != nil {
		return nil, 0, 0, err
	}
	f.lastPayloadSize = zb.Len()
	return zb, consumed, skipped, nil
}
