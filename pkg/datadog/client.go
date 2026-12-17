package datadog

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/pkg/errors"
	"go.uber.org/zap"
	// the Mozilla root certificates, used only when the system has none, like on dd-wrt
	_ "golang.org/x/crypto/x509roots/fallback"
)

/*
curl  -X POST -H "Content-type: application/json" \
-d "{ \"series\" :
         [{\"metric\":\"test.metric\",
          \"points\":[[$currenttime, 20]],
          \"type\":\"rate\",
          \"interval\": 20,
          \"host\":\"test.example.com\",
          \"tags\":[\"environment:test\"]}
        ]
}" \
"https://api.datadoghq.com/api/v1/series?api_key="<DATADOG_API_KEY>""

The client sends the key in the DD-API-KEY header instead:
the errors of a failed request print its URL, and they are logged.
*/

const (
	contentType         = "Content-Type"
	typeApplicationJson = "application/json"

	contentEncoding = "Content-Encoding"
	encodingDeflate = "deflate"

	headerAPIKey = "DD-API-KEY"
	headerAPPKey = "DD-APPLICATION-KEY"

	// the part of an error response kept in the error message
	maxErrorBodySize = 4 << 10

	MinimalSendInterval = time.Second * 5
	DefaultSendInterval = time.Second * 60

	hostTagsTimeout  = time.Second * 5
	hostTagsRefresh  = time.Hour
	hostTagsMinRetry = time.Minute

	// on a typical series payload, the default level is about 3.5 times cheaper than zlib.BestCompression,
	// for a payload about 12% bigger: 2.5% of the JSON size instead of 2.2%
	compressionLevel = zlib.DefaultCompression
)

type Config struct {
	Host     string
	HostTags []string
	ChanSize int

	DatadogAPIKey string
	DatadogAPPKey string

	SendInterval  time.Duration
	ClientMetrics *ClientMetrics
	Logger        *zap.Config
}

type ClientMetrics struct {
	sync.RWMutex

	SentLogsBytes  float64
	SentLogsErrors float64

	SentSeriesBytes  float64
	SentSeries       float64
	SentSeriesErrors float64

	StoreAggregations float64
}

type Client struct {
	conf *Config

	httpClient                      *http.Client
	seriesURL, hostTagsURL, logsURL string

	hostTagsRefresh, hostTagsMinRetry time.Duration

	ChanSeries chan metrics.Series
	Stats      *ClientMetrics

	// zw compresses the series payloads, protected by zmu: SendSeries runs from Run and from MetricClientShutdown.
	// It is reused because a zlib writer allocates about 800KB.
	zmu sync.Mutex
	zw  *zlib.Writer
	// lastPayloadSize is the size of the last compressed payload, to size the next buffer, protected by zmu
	lastPayloadSize int
	// encBuf holds the JSON of the series before their compression, protected by zmu
	encBuf []byte
}

func NewClient(conf *Config) *Client {
	httpClient := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
		},
		Timeout: time.Second * 15,
	}
	clientMetrics := conf.ClientMetrics
	if conf.ClientMetrics == nil {
		clientMetrics = &ClientMetrics{}
	}
	if conf.SendInterval < MinimalSendInterval {
		conf.SendInterval = DefaultSendInterval
	}
	return &Client{
		httpClient: httpClient,
		conf:       conf,

		// no key in the URLs, see headerAPIKey
		seriesURL:   "https://api.datadoghq.com/api/v1/series",
		hostTagsURL: "https://api.datadoghq.com/api/v1/tags/hosts/" + url.PathEscape(conf.Host),
		// the logs carry their host in a host attribute, the monitoring daemon's logger adds it
		logsURL:    "https://http-intake.logs.datadoghq.com/api/v2/logs",
		ChanSeries: make(chan metrics.Series, conf.ChanSize),

		hostTagsRefresh:  hostTagsRefresh,
		hostTagsMinRetry: hostTagsMinRetry,

		Stats: clientMetrics,
	}
}

type Payload struct {
	Series []metrics.Series `json:"series"`
}

type HostTags struct {
	Host string   `json:"host"`
	Tags []string `json:"tags"`
}

// statusError is an API answer with an error status code.
type statusError struct {
	statusCode int
	msg        string
}

func (e *statusError) Error() string { return e.msg }

// Permanent reports whether retrying the request can't fix the error:
// a bad request, invalid keys, or a payload too large.
// The log forwarder drops the logs Datadog rejects with such an error.
func (e *statusError) Permanent() bool {
	switch e.statusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestEntityTooLarge:
		return true
	}
	return false
}

// isPermanent reports whether err is a *statusError that retrying the request can't fix.
func isPermanent(err error) bool {
	var s *statusError
	return errors.As(err, &s) && s.Permanent()
}

func (c *Client) UpdateHostTags(ctx context.Context, tags []string) error {
	if len(tags) == 0 {
		return nil
	}

	// TODO find a good logger/workflow to debug this
	zap.L().Debug("sending host tags", zap.Strings("tags", tags))

	var buff bytes.Buffer
	err := json.NewEncoder(&buff).Encode(&HostTags{
		Host: c.conf.Host,
		Tags: tags,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.hostTagsURL, &buff)
	if err != nil {
		return err
	}
	req.Header.Set(contentType, typeApplicationJson)
	req.Header.Set(headerAPPKey, c.conf.DatadogAPPKey)
	err = c.do(req)
	var statusErr *statusError
	if !errors.As(err, &statusErr) {
		return err
	}
	appKey, keyErr := hideKey(c.conf.DatadogAPPKey)
	if keyErr != nil {
		statusErr.msg = fmt.Sprintf("failed to update host tags %s: %v %q", statusErr.msg, keyErr, tags)
		return statusErr
	}
	statusErr.msg = fmt.Sprintf("failed to update host tags %s APP=%q %q", statusErr.msg, appKey, tags)
	return statusErr
}

// do sends req with the API key, and closes the response body.
// An answer with an error status code returns a *statusError: its message has the status code,
// the hidden API key and the beginning of the response body.
func (c *Client) do(req *http.Request) error {
	req.Header.Set(headerAPIKey, c.conf.DatadogAPIKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 300 {
		// From https://golang.org/pkg/net/http/#Response:
		// The default HTTP client's Transport may not reuse HTTP/1.x "keep-alive"
		// TCP connections if the Body is not read to completion and closed.
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
	if err != nil {
		return fmt.Errorf("status code: %d: failed to read the response: %w", resp.StatusCode, err)
	}
	statusErr := &statusError{statusCode: resp.StatusCode}
	apiKey, err := hideKey(c.conf.DatadogAPIKey)
	if err != nil {
		statusErr.msg = fmt.Sprintf("status code: %d: %v %s", resp.StatusCode, err, body)
		return statusErr
	}
	statusErr.msg = fmt.Sprintf("status code: %d API=%q %s", resp.StatusCode, apiKey, body)
	return statusErr
}

// Run aggregates the series received on ChanSeries and sends them every SendInterval,
// until ctx is done or ChanSeries is closed: then it sends the pending series and returns.
func (c *Client) Run(ctx context.Context) {
	store := metrics.NewAggregationStore()
	// the series of each payload, reused from one send to the next
	var payload []metrics.Series

	seriesTicker := time.NewTicker(c.conf.SendInterval)
	defer seriesTicker.Stop()

	// the host tags are updated in the background, once the host exists in Datadog: after the first series
	seriesSent := make(chan struct{})
	seriesSignaled := len(c.conf.HostTags) == 0
	if !seriesSignaled {
		hostTagsWaitGroup := &sync.WaitGroup{}
		defer hostTagsWaitGroup.Wait()
		// cancelled before the wait: Run also returns when ChanSeries is closed, with ctx still running
		hostTagsCtx, hostTagsCancel := context.WithCancel(ctx)
		defer hostTagsCancel()
		hostTagsWaitGroup.Add(1)
		go func() {
			c.runHostTags(hostTagsCtx, seriesSent)
			hostTagsWaitGroup.Done()
		}()
	}

	zap.L().Info("sending metrics periodically", zap.Duration("sendInterval", c.conf.SendInterval))

	for {
		select {
		case <-ctx.Done():
			c.drainChanSeries(store)
			c.sendPendingSeries(store)
			return

		case s, ok := <-c.ChanSeries:
			if !ok {
				// a closed channel always receives: without returning, the loop spins
				c.sendPendingSeries(store)
				return
			}
			if !finitePoints(&s) {
				continue
			}
			aggregateCount := store.Aggregate(&s)
			c.Stats.Lock()
			c.Stats.StoreAggregations += float64(aggregateCount)
			c.Stats.Unlock()

		case <-seriesTicker.C:
			storeLen := store.Len()
			zctx := zap.L().With(
				zap.Int("storeLen", storeLen),
			)
			if storeLen == 0 {
				zctx.Debug("no series cached")
				continue
			}
			ctxTimeout, cancel := context.WithTimeout(ctx, c.conf.SendInterval)
			payload = store.AppendSeries(payload[:0])
			err := c.SendSeries(ctxTimeout, payload)
			cancel()
			payload = releaseSeries(payload)
			if err == nil {
				zctx.Info("successfully sent series")
				store.Reset()
				if !seriesSignaled {
					close(seriesSent)
					seriesSignaled = true
				}
				continue
			}
			c.Stats.Lock()
			c.Stats.SentSeriesErrors++
			c.Stats.Unlock()
			gcThreshold := metrics.DatadogMetricsMaxAge()
			gc := store.GarbageCollect(gcThreshold)
			zctx.Error("failed to send series",
				zap.Error(err),
				zap.Int("garbageCollected", gc),
				zap.Float64("garbageCollectionThreshold", gcThreshold),
			)
		}
	}
}

// releaseSeries clears series, for its points and tags to be collected after the reset of the store.
// It returns nil when series has much more room than it used, like after an outage, to release its memory.
func releaseSeries(series []metrics.Series) []metrics.Series {
	clear(series)
	if cap(series) > 2*len(series)+64 {
		return nil
	}
	return series[:0]
}

// sendPendingSeries sends the series of store before the end of Run, with a timeout of its own.
func (c *Client) sendPendingSeries(store *metrics.AggregationStore) {
	const timeout = 5 * time.Second

	storeLen := store.Len()
	if storeLen > 0 {
		zctx := zap.L().With(
			zap.Int("storeLen", storeLen),
			zap.Duration("timeout", timeout),
		)
		zctx.Info("sending pending series")
		ctxTimeout, cancel := context.WithTimeout(context.Background(), timeout)
		err := c.SendSeries(ctxTimeout, store.Series())
		cancel()
		if err != nil {
			zctx.Error("end of datadog client with pending series", zap.Error(err))
			return
		}
	}
	zap.L().Info("end of datadog client")
}

func isFinitePoint(p [2]float64) bool {
	return !math.IsNaN(p[0]) && !math.IsInf(p[0], 0) && !math.IsNaN(p[1]) && !math.IsInf(p[1], 0)
}

// finitePoints removes the NaN and infinite points of s, and reports if points remain.
// JSON can't encode them: a single one would fail every send of the store, until it ages out.
// The points are copied when some are removed: the sender may still use their backing array.
func finitePoints(s *metrics.Series) bool {
	n := 0
	for _, p := range s.Points {
		if isFinitePoint(p) {
			n++
		}
	}
	if n == len(s.Points) {
		return n > 0
	}
	zap.L().Debug("dropped non-finite points", zap.String("metric", s.Metric), zap.Int("points", len(s.Points)-n))
	points := make([][2]float64, 0, n)
	for _, p := range s.Points {
		if isFinitePoint(p) {
			points = append(points, p)
		}
	}
	s.Points = points
	return n > 0
}

// drainChanSeries aggregates the series buffered in ChanSeries, without waiting for more.
func (c *Client) drainChanSeries(store *metrics.AggregationStore) {
	for {
		select {
		case s, ok := <-c.ChanSeries:
			if !ok {
				return
			}
			if finitePoints(&s) {
				store.Aggregate(&s)
			}
		default:
			return
		}
	}
}

// runHostTags updates the host tags once seriesSent is closed, then every hostTagsRefresh, until ctx is done.
// A failed update is retried with an exponential backoff, from hostTagsMinRetry up to hostTagsRefresh.
// A failure that a retry can't fix (bad request, invalid keys) stops the updates.
func (c *Client) runHostTags(ctx context.Context, seriesSent <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-seriesSent:
	}
	zctx := zap.L().With(zap.Strings("hostTags", c.conf.HostTags))
	retry := c.hostTagsMinRetry
	for {
		ctxTimeout, cancel := context.WithTimeout(ctx, hostTagsTimeout)
		err := c.UpdateHostTags(ctxTimeout, c.conf.HostTags)
		cancel()
		if ctx.Err() != nil {
			return
		}
		next := c.hostTagsRefresh
		switch {
		case err == nil:
			zctx.Info("successfully updated host tags", zap.Duration("next", next))
			retry = c.hostTagsMinRetry
		case isPermanent(err):
			zctx.Error("failed to update host tags, giving up: check the APP key and the tags", zap.Error(err))
			return
		default:
			next = retry
			zctx.Error("failed to update host tags", zap.Error(err), zap.Duration("retryIn", next))
			retry = min(retry*2, c.hostTagsRefresh)
		}
		timer := time.NewTimer(next)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func hideKey(key string) (string, error) {
	const end = "***"
	if key == "" {
		return "", errors.New("invalid empty API/APP Key")
	}
	if len(key) < 8 {
		return "", errors.New("invalid API/APP Key")
	}
	return key[:8] + end, nil
}

func (c *Client) SendSeries(ctx context.Context, series []metrics.Series) error {
	if len(series) == 0 {
		return nil
	}

	zb, err := c.compressSeries(series)
	if err != nil {
		return err
	}
	bodyLen := float64(zb.Len())

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.seriesURL, zb)
	if err != nil {
		return err
	}
	req.Header.Set(contentType, typeApplicationJson)
	req.Header.Set(contentEncoding, encodingDeflate)
	err = c.do(req)
	if err != nil {
		var statusErr *statusError
		if errors.As(err, &statusErr) {
			statusErr.msg = "failed to send series " + statusErr.msg
		}
		return err
	}
	// internal self metrics/counters
	c.Stats.Lock()
	c.Stats.SentSeriesBytes += bodyLen
	c.Stats.SentSeries += float64(len(series))
	c.Stats.Unlock()
	return nil
}

var (
	payloadStart = []byte(`{"series":[`)
	payloadEnd   = []byte("]}\n")
)

// encodeFlushSize is the size of encoded series compressSeries buffers before writing them to the compressor:
// big enough to make few calls to zlib, small enough to keep encBuf small on routers.
const encodeFlushSize = 32 << 10

// compressSeries returns the zlib compressed JSON Payload of series.
// The series are encoded by appendSeries into encBuf, written to the compressor every encodeFlushSize:
// the uncompressed payload, megabytes after an outage, is never held in memory.
func (c *Client) compressSeries(series []metrics.Series) (*bytes.Buffer, error) {
	c.zmu.Lock()
	defer c.zmu.Unlock()
	// a new buffer for each request: the HTTP transport may still read the body after the response
	zb := bytes.NewBuffer(make([]byte, 0, c.lastPayloadSize+c.lastPayloadSize/4))
	if c.zw == nil {
		w, err := zlib.NewWriterLevel(zb, compressionLevel)
		if err != nil {
			return nil, err
		}
		c.zw = w
	} else {
		c.zw.Reset(zb)
	}
	b := append(c.encBuf[:0], payloadStart...)
	var err error
	for i := range series {
		if i > 0 {
			b = append(b, ',')
		}
		b, err = appendSeries(b, &series[i])
		if err != nil {
			return nil, err
		}
		if len(b) < encodeFlushSize {
			continue
		}
		_, err = c.zw.Write(b)
		if err != nil {
			return nil, err
		}
		b = b[:0]
	}
	b = append(b, payloadEnd...)
	_, err = c.zw.Write(b)
	if err != nil {
		return nil, err
	}
	// kept for the next payload, unless a series with many points grew it far past the flush size
	if cap(b) <= 2*encodeFlushSize {
		c.encBuf = b[:0]
	}
	err = c.zw.Close()
	if err != nil {
		return nil, err
	}
	c.lastPayloadSize = zb.Len()
	return zb, nil
}

// SendLogs sends buffer to the Datadog logs intake: a zlib compressed JSON array of at most 1000 logs,
// under 5MB uncompressed. pkg/datadog/forward builds it from the zap JSON lines.
func (c *Client) SendLogs(ctx context.Context, buffer *bytes.Buffer) error {
	bufferLen := buffer.Len()
	if bufferLen == 0 {
		return nil
	}

	logsBytes := float64(bufferLen)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.logsURL, buffer)
	if err != nil {
		return err
	}

	req.Header.Set(contentType, typeApplicationJson)
	req.Header.Set(contentEncoding, encodingDeflate)
	err = c.do(req)
	if err != nil {
		c.Stats.Lock()
		c.Stats.SentLogsErrors++
		c.Stats.Unlock()
		var statusErr *statusError
		if errors.As(err, &statusErr) {
			statusErr.msg = "failed to send logs " + statusErr.msg
		}
		return err
	}
	// internal self metrics/counters
	c.Stats.Lock()
	c.Stats.SentLogsBytes += logsBytes
	c.Stats.Unlock()
	return nil
}

func (c *Client) MetricClientUp(host string, tags ...string) {
	c.ChanSeries <- metrics.Series{
		Metric: "client.up",
		Type:   metrics.TypeGauge,
		Points: [][2]float64{
			{
				float64(time.Now().Unix()),
				1,
			},
		},
		Host: host,
		Tags: tags,
	}
}

func (c *Client) MetricClientShutdown(ctx context.Context, host string, tags ...string) error {
	return c.SendSeries(ctx, []metrics.Series{
		{
			Metric: "client.shutdown",
			Type:   metrics.TypeGauge,
			Points: [][2]float64{
				{
					float64(time.Now().Unix()),
					1,
				},
			},
			Host: host,
			Tags: tags,
		},
	})
}
