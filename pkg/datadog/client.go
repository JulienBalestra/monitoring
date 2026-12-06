package datadog

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/pkg/errors"
	"go.uber.org/zap"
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
*/

const (
	contentType         = "Content-Type"
	typeApplicationJson = "application/json"

	contentEncoding = "Content-Encoding"
	encodingDeflate = "deflate"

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
}

func NewClient(conf *Config) *Client {
	httpClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // TODO this is needed on dd-wrt, load certificate authority there
			},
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

		seriesURL:   "https://api.datadoghq.com/api/v1/series?api_key=" + conf.DatadogAPIKey,
		hostTagsURL: "https://api.datadoghq.com/api/v1/tags/hosts/" + conf.Host,
		logsURL: "https://http-intake.logs.datadoghq.com/v1/input/" + conf.DatadogAPIKey +
			"?hostname=" + conf.Host,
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

// isPermanent reports whether retrying the request can't fix err: a bad request, or invalid keys.
func isPermanent(err error) bool {
	var s *statusError
	if !errors.As(err, &s) {
		return false
	}
	switch s.statusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return true
	}
	return false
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
	req.Header.Set("DD-API-KEY", c.conf.DatadogAPIKey)
	req.Header.Set("DD-APPLICATION-KEY", c.conf.DatadogAPPKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}

	if resp.StatusCode < 300 {
		// From https://golang.org/pkg/net/http/#Response:
		// The default HTTP client's Transport may not reuse HTTP/1.x "keep-alive"
		// TCP connections if the Body is not read to completion and closed.
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	statusErr := &statusError{statusCode: resp.StatusCode}
	apiKey, err := hideKey(c.conf.DatadogAPIKey)
	if err != nil {
		statusErr.msg = fmt.Sprintf("failed to update host tags status code: %d: %v %s %q", resp.StatusCode, err, string(bodyBytes), tags)
		return statusErr
	}
	appKey, err := hideKey(c.conf.DatadogAPPKey)
	if err != nil {
		statusErr.msg = fmt.Sprintf("failed to update host tags status code: %d: %v %s %q", resp.StatusCode, err, string(bodyBytes), tags)
		return statusErr
	}
	statusErr.msg = fmt.Sprintf("failed to update host tags status code: %d APP=%q API=%q %s %q", resp.StatusCode, appKey, apiKey, string(bodyBytes), tags)
	return statusErr
}

func (c *Client) Run(ctx context.Context) {
	const timeout = 5 * time.Second

	store := metrics.NewAggregationStore()

	seriesTicker := time.NewTicker(c.conf.SendInterval)
	defer seriesTicker.Stop()

	// the host tags are updated in the background, once the host exists in Datadog: after the first series
	seriesSent := make(chan struct{})
	seriesSignaled := len(c.conf.HostTags) == 0
	if !seriesSignaled {
		hostTagsWaitGroup := &sync.WaitGroup{}
		defer hostTagsWaitGroup.Wait()
		hostTagsWaitGroup.Add(1)
		go func() {
			c.runHostTags(ctx, seriesSent)
			hostTagsWaitGroup.Done()
		}()
	}

	zap.L().Info("sending metrics periodically", zap.Duration("sendInterval", c.conf.SendInterval))

	for {
		select {
		case <-ctx.Done():
			c.drainChanSeries(store)
			storeLen := store.Len()
			if storeLen > 0 {
				zctx := zap.L().With(
					zap.Int("storeLen", storeLen),
					zap.Duration("timeout", timeout),
				)
				// TODO find something better
				zctx.Info("sending pending series")
				ctxTimeout, cancel := context.WithTimeout(context.TODO(), timeout)
				err := c.SendSeries(ctxTimeout, store.Series())
				cancel()
				if err != nil {
					zctx.Error("end of datadog client with pending series", zap.Error(err))
					return
				}
			}
			zap.L().Info("end of datadog client")
			return

		case s := <-c.ChanSeries:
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
			err := c.SendSeries(ctxTimeout, store.Series())
			cancel()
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

// finitePoints removes the NaN and infinite points of s, and reports if points remain.
// JSON can't encode them: a single one would fail every send of the store, until it ages out.
func finitePoints(s *metrics.Series) bool {
	i := 0
	for _, p := range s.Points {
		if math.IsNaN(p[0]) || math.IsInf(p[0], 0) || math.IsNaN(p[1]) || math.IsInf(p[1], 0) {
			continue
		}
		s.Points[i] = p
		i++
	}
	if i < len(s.Points) {
		zap.L().Debug("dropped non-finite points", zap.String("metric", s.Metric), zap.Int("points", len(s.Points)-i))
	}
	s.Points = s.Points[:i]
	return i > 0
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
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode < 300 {
		// internal self metrics/counters
		c.Stats.Lock()
		c.Stats.SentSeriesBytes += bodyLen
		c.Stats.SentSeries += float64(len(series))
		c.Stats.Unlock()

		// From https://golang.org/pkg/net/http/#Response:
		// The default HTTP client's Transport may not reuse HTTP/1.x "keep-alive"
		// TCP connections if the Body is not read to completion and closed.
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	apiKey, err := hideKey(c.conf.DatadogAPIKey)
	if err != nil {
		return fmt.Errorf("failed to send series status code: %d: %v %s", resp.StatusCode, err, string(bodyBytes))
	}
	return fmt.Errorf("failed to send series status code: %d API=%q %s", resp.StatusCode, apiKey, string(bodyBytes))
}

// compressSeries returns the zlib compressed JSON payload of series.
func (c *Client) compressSeries(series []metrics.Series) (*bytes.Buffer, error) {
	// a new buffer for each request: the HTTP transport may still read the body after the response
	zb := &bytes.Buffer{}
	c.zmu.Lock()
	defer c.zmu.Unlock()
	if c.zw == nil {
		w, err := zlib.NewWriterLevel(zb, compressionLevel)
		if err != nil {
			return nil, err
		}
		c.zw = w
	} else {
		c.zw.Reset(zb)
	}
	err := json.NewEncoder(c.zw).Encode(Payload{Series: series})
	if err != nil {
		return nil, err
	}
	err = c.zw.Close()
	if err != nil {
		return nil, err
	}
	return zb, nil
}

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

	req.Header.Set(contentType, "text/plain")
	req.Header.Set(contentEncoding, encodingDeflate)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.Stats.Lock()
		c.Stats.SentLogsErrors++
		c.Stats.Unlock()
		return err
	}
	if resp.StatusCode < 300 {
		// internal self metrics/counters
		c.Stats.Lock()
		c.Stats.SentLogsBytes += logsBytes
		c.Stats.Unlock()

		// From https://golang.org/pkg/net/http/#Response:
		// The default HTTP client's Transport may not reuse HTTP/1.x "keep-alive"
		// TCP connections if the Body is not read to completion and closed.
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}
	c.Stats.Lock()
	c.Stats.SentLogsErrors++
	c.Stats.Unlock()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	apiKey, err := hideKey(c.conf.DatadogAPIKey)
	if err != nil {
		return fmt.Errorf("failed to send logs status code: %d: %v %s", resp.StatusCode, err, string(bodyBytes))
	}
	return fmt.Errorf("failed to send logs status code: %d API=%q %s", resp.StatusCode, apiKey, string(bodyBytes))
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
