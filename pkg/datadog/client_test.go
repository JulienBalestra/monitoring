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
	"net/http/httptest"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClientSendInterval(t *testing.T) {
	for _, tc := range []struct {
		in, want time.Duration
	}{
		{0, DefaultSendInterval},
		{MinimalSendInterval - time.Second, DefaultSendInterval},
		{MinimalSendInterval, MinimalSendInterval},
		{time.Second * 35, time.Second * 35},
	} {
		c := NewClient(&Config{SendInterval: tc.in})
		assert.Equal(t, tc.want, c.conf.SendInterval, "send interval %s", tc.in)
	}
}

func TestUpdateHostTags(t *testing.T) {
	var gotMethod, gotPath, gotAPIKey, gotAPPKey string
	var gotBody HostTags
	status := http.StatusCreated
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotAPIKey, gotAPPKey = r.Header.Get("DD-API-KEY"), r.Header.Get("DD-APPLICATION-KEY")
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&gotBody))
		w.WriteHeader(status)
	}))
	defer srv.Close()

	c := NewClient(&Config{
		Host:          "router",
		DatadogAPIKey: "api-key-0123456789",
		DatadogAPPKey: "app-key-0123456789",
	})
	assert.Equal(t, "https://api.datadoghq.com/api/v1/tags/hosts/router", c.hostTagsURL)
	c.hostTagsURL = srv.URL + "/api/v1/tags/hosts/router"
	c.httpClient = srv.Client()

	ctx := context.Background()
	require.NoError(t, c.UpdateHostTags(ctx, []string{"os:dd-wrt"}))
	assert.Equal(t, http.MethodPut, gotMethod)
	assert.Equal(t, "/api/v1/tags/hosts/router", gotPath)
	assert.Equal(t, "api-key-0123456789", gotAPIKey)
	assert.Equal(t, "app-key-0123456789", gotAPPKey)
	assert.Equal(t, HostTags{Host: "router", Tags: []string{"os:dd-wrt"}}, gotBody)

	status = http.StatusForbidden
	err := c.UpdateHostTags(ctx, []string{"os:dd-wrt"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to update host tags status code: 403")
	assert.NotContains(t, err.Error(), "0123456789")

	// no tags: no request
	gotMethod = ""
	require.NoError(t, c.UpdateHostTags(ctx, nil))
	assert.Empty(t, gotMethod)
}

// newHostTagsTestClient answers the host tags requests with the statuses, the last one repeats.
func newHostTagsTestClient(t *testing.T, statuses ...int) (*Client, *atomic.Int32) {
	t.Helper()
	requests := &atomic.Int32{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := int(requests.Add(1))
		w.WriteHeader(statuses[min(n, len(statuses))-1])
	}))
	t.Cleanup(srv.Close)

	c := NewClient(&Config{
		Host:          "router",
		HostTags:      []string{"os:dd-wrt"},
		DatadogAPIKey: "api-key-0123456789",
		DatadogAPPKey: "app-key-0123456789",
	})
	c.hostTagsURL = srv.URL + "/api/v1/tags/hosts/router"
	c.httpClient = srv.Client()
	c.hostTagsMinRetry = 10 * time.Millisecond
	c.hostTagsRefresh = 40 * time.Millisecond
	return c, requests
}

func startHostTags(t *testing.T, c *Client) (seriesSent chan struct{}, done chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	seriesSent, done = make(chan struct{}), make(chan struct{})
	go func() {
		c.runHostTags(ctx, seriesSent)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return seriesSent, done
}

func TestRunHostTagsRetriesThenRefreshes(t *testing.T) {
	// the host isn't known yet, then the updates succeed
	c, requests := newHostTagsTestClient(t, http.StatusNotFound, http.StatusNotFound, http.StatusCreated)
	seriesSent, _ := startHostTags(t, c)

	time.Sleep(50 * time.Millisecond)
	assert.Zero(t, requests.Load(), "no update before the first series")

	close(seriesSent)
	// 2 retries, then a refresh after the success
	require.Eventually(t, func() bool { return requests.Load() >= 4 }, 5*time.Second, 5*time.Millisecond)
}

func TestRunHostTagsStopsOnPermanentErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden} {
		c, requests := newHostTagsTestClient(t, status)
		seriesSent, done := startHostTags(t, c)
		close(seriesSent)

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("status %d: the host tags updates didn't stop", status)
		}
		assert.Equal(t, int32(1), requests.Load(), "status %d", status)
	}
}

func TestIsPermanent(t *testing.T) {
	assert.True(t, isPermanent(&statusError{statusCode: http.StatusBadRequest}))
	assert.True(t, isPermanent(&statusError{statusCode: http.StatusUnauthorized}))
	assert.True(t, isPermanent(&statusError{statusCode: http.StatusForbidden}))
	assert.True(t, isPermanent(&statusError{statusCode: http.StatusRequestEntityTooLarge}))
	assert.True(t, isPermanent(fmt.Errorf("wrapped: %w", &statusError{statusCode: http.StatusForbidden})))
	assert.False(t, isPermanent(&statusError{statusCode: http.StatusTooManyRequests}))
	assert.False(t, isPermanent(&statusError{statusCode: http.StatusNotFound}))
	assert.False(t, isPermanent(&statusError{statusCode: http.StatusServiceUnavailable}))
	assert.False(t, isPermanent(context.DeadlineExceeded))
}

// SendSeries reuses one zlib writer: concurrent sends must still produce valid and distinct payloads.
func TestSendSeriesConcurrentPayloads(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, encodingDeflate, r.Header.Get(contentEncoding))
		zr, err := zlib.NewReader(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		var p Payload
		if !assert.NoError(t, json.NewDecoder(zr).Decode(&p)) {
			return
		}
		mu.Lock()
		for _, s := range p.Series {
			got = append(got, s.Metric)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	c := NewClient(&Config{Host: "router", DatadogAPIKey: "api-key-0123456789"})
	c.seriesURL = srv.URL
	c.httpClient = srv.Client()

	const sends = 8
	var want []string
	wg := sync.WaitGroup{}
	for i := 0; i < sends; i++ {
		name := "metric." + strconv.Itoa(i)
		want = append(want, name)
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.NoError(t, c.SendSeries(context.Background(), []metrics.Series{{
				Metric: name,
				Points: [][2]float64{{float64(time.Now().Unix()), 1}},
				Type:   metrics.TypeGauge,
				Host:   "router",
			}}))
		}()
	}
	wg.Wait()
	sort.Strings(got)
	sort.Strings(want)
	assert.Equal(t, want, got)
	assert.Equal(t, float64(sends), c.Stats.SentSeries)
}

// On cancellation, Run sends the series still buffered in ChanSeries.
func TestRunSendsBufferedSeriesOnCancel(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zr, err := zlib.NewReader(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		var p Payload
		if !assert.NoError(t, json.NewDecoder(zr).Decode(&p)) {
			return
		}
		mu.Lock()
		for _, s := range p.Series {
			got = append(got, s.Metric)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	c := NewClient(&Config{Host: "router", DatadogAPIKey: "api-key-0123456789", ChanSize: 10, SendInterval: time.Hour})
	c.seriesURL = srv.URL
	c.httpClient = srv.Client()
	for _, name := range []string{"metric.a", "metric.b", "metric.c"} {
		c.ChanSeries <- metrics.Series{
			Metric: name,
			Points: [][2]float64{{float64(time.Now().Unix()), 1}},
			Type:   metrics.TypeGauge,
			Host:   "router",
		}
	}
	// JSON can't encode them, they must not fail the payload
	for _, v := range []float64{math.NaN(), math.Inf(1)} {
		c.ChanSeries <- metrics.Series{
			Metric: "metric.nan",
			Points: [][2]float64{{float64(time.Now().Unix()), v}},
			Type:   metrics.TypeGauge,
			Host:   "router",
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Run(ctx)

	mu.Lock()
	defer mu.Unlock()
	sort.Strings(got)
	assert.Equal(t, []string{"metric.a", "metric.b", "metric.c"}, got)
	assert.Len(t, c.ChanSeries, 0)
}

func TestFinitePoints(t *testing.T) {
	s := metrics.Series{Points: [][2]float64{{1, 1}, {2, math.NaN()}, {3, 3}, {math.Inf(-1), 4}, {5, math.Inf(1)}}}
	assert.True(t, finitePoints(&s))
	assert.Equal(t, [][2]float64{{1, 1}, {3, 3}}, s.Points)

	s = metrics.Series{Points: [][2]float64{{1, math.NaN()}}}
	assert.False(t, finitePoints(&s))
	assert.Len(t, s.Points, 0)
}

const testAPIKey = "api-key-0123456789"

// newSeriesTestServer decodes the series payloads, after checking the API key header.
func newSeriesTestServer(t *testing.T, status int) (*httptest.Server, func() []metrics.Series) {
	t.Helper()
	var mu sync.Mutex
	var got []metrics.Series
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, testAPIKey, r.Header.Get(headerAPIKey))
		assert.NotContains(t, r.URL.String(), testAPIKey)
		zr, err := zlib.NewReader(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		var p Payload
		if !assert.NoError(t, json.NewDecoder(zr).Decode(&p)) {
			return
		}
		mu.Lock()
		got = append(got, p.Series...)
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []metrics.Series {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
}

// The errors of a failed request print its URL: the key must not be in it.
func TestAPIKeyNotInURLs(t *testing.T) {
	c := NewClient(&Config{Host: "my router", DatadogAPIKey: testAPIKey})
	for _, u := range []string{c.seriesURL, c.logsURL, c.hostTagsURL} {
		assert.NotContains(t, u, testAPIKey)
	}
	assert.Equal(t, "https://http-intake.logs.datadoghq.com/api/v2/logs", c.logsURL)
	assert.Equal(t, "https://api.datadoghq.com/api/v1/tags/hosts/my%20router", c.hostTagsURL)

	// a connection error
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	c.seriesURL, c.logsURL = srv.URL, srv.URL
	c.httpClient = srv.Client()
	srv.Close()
	err := c.SendSeries(context.Background(), []metrics.Series{{Metric: "m", Points: [][2]float64{{1, 1}}}})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testAPIKey)
	err = c.SendLogs(context.Background(), bytes.NewBufferString("log"))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testAPIKey)
}

func TestSendErrorStatus(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, testAPIKey, r.Header.Get(headerAPIKey))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(bytes.Repeat([]byte("x"), 2*maxErrorBodySize))
	}))
	defer srv.Close()
	c := NewClient(&Config{Host: "router", DatadogAPIKey: testAPIKey})
	c.seriesURL, c.logsURL = srv.URL, srv.URL
	c.httpClient = srv.Client()

	err := c.SendSeries(context.Background(), []metrics.Series{{Metric: "m", Points: [][2]float64{{1, 1}}}})
	require.Error(t, err)
	assert.True(t, isPermanent(err))
	assert.Contains(t, err.Error(), `failed to send series status code: 403 API="api-key-***"`)
	assert.Less(t, len(err.Error()), maxErrorBodySize+100, "the response body is truncated")
	assert.Equal(t, float64(0), c.Stats.SentSeries)

	err = c.SendLogs(context.Background(), bytes.NewBufferString("log"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to send logs status code: 403")
	assert.Equal(t, float64(1), c.Stats.SentLogsErrors)
}

func TestSendLogs(t *testing.T) {
	const logs = `[{"message":"hello","host":"router"}]`
	var zb bytes.Buffer
	zw := zlib.NewWriter(&zb)
	_, err := zw.Write([]byte(logs))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	compressedLen := zb.Len()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, testAPIKey, r.Header.Get(headerAPIKey))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "deflate", r.Header.Get("Content-Encoding"))
		zr, err := zlib.NewReader(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		b, err := io.ReadAll(zr)
		assert.NoError(t, err)
		assert.Equal(t, logs, string(b))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	c := NewClient(&Config{Host: "router", DatadogAPIKey: testAPIKey})
	c.logsURL = srv.URL
	c.httpClient = srv.Client()

	require.NoError(t, c.SendLogs(context.Background(), &zb))
	assert.Equal(t, float64(compressedLen), c.Stats.SentLogsBytes)
	assert.Zero(t, c.Stats.SentLogsErrors)

	// nothing to send
	require.NoError(t, c.SendLogs(context.Background(), &bytes.Buffer{}))
	assert.Equal(t, float64(compressedLen), c.Stats.SentLogsBytes)
}

// A closed ChanSeries ends Run, after sending the pending series: it must not spin, nor wait for ctx.
func TestRunReturnsOnClosedChanSeries(t *testing.T) {
	srv, got := newSeriesTestServer(t, http.StatusAccepted)
	c := NewClient(&Config{
		Host:          "router",
		HostTags:      []string{"os:dd-wrt"},
		DatadogAPIKey: testAPIKey,
		DatadogAPPKey: testAPIKey,
		ChanSize:      1,
		SendInterval:  time.Hour,
	})
	c.seriesURL = srv.URL
	c.httpClient = srv.Client()
	c.ChanSeries <- metrics.Series{Metric: "metric.a", Points: [][2]float64{{float64(time.Now().Unix()), 1}}}
	close(c.ChanSeries)

	done := make(chan struct{})
	go func() {
		c.Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't return")
	}
	require.Len(t, got(), 1)
	assert.Equal(t, "metric.a", got()[0].Metric)
}

// The streamed payload decodes like the encoding of a Payload.
func TestCompressSeriesPayload(t *testing.T) {
	c := NewClient(&Config{Host: "router", DatadogAPIKey: testAPIKey})
	for _, n := range []int{1, 2, 100} {
		series := benchSeries(n)
		zb, err := c.compressSeries(series)
		require.NoError(t, err)
		zr, err := zlib.NewReader(zb)
		require.NoError(t, err)
		b, err := io.ReadAll(zr)
		require.NoError(t, err)
		require.True(t, json.Valid(b))
		var p Payload
		require.NoError(t, json.Unmarshal(b, &p))
		assert.Equal(t, Payload{Series: series}, p)
	}
}

func TestFinitePointsKeepsTheSenderPoints(t *testing.T) {
	points := [][2]float64{{1, math.NaN()}, {2, 2}}
	s := metrics.Series{Points: points}
	assert.True(t, finitePoints(&s))
	assert.Equal(t, [][2]float64{{2, 2}}, s.Points)
	assert.True(t, math.IsNaN(points[0][1]))
	assert.Equal(t, [2]float64{2, 2}, points[1])
}

func benchSeries(n int) []metrics.Series {
	series := make([]metrics.Series, n)
	for i := range series {
		series[i] = metrics.Series{
			Metric:   "network.statistics.rx_bytes",
			Points:   [][2]float64{{float64(1700000000 + i), float64(i)}},
			Type:     metrics.TypeCount,
			Interval: 10,
			Host:     "router",
			Tags:     []string{"collector:network-statistics", "device:eth" + strconv.Itoa(i), "os:dd-wrt"},
		}
	}
	return series
}

func BenchmarkCompressSeries(b *testing.B) {
	c := NewClient(&Config{Host: "router", DatadogAPIKey: testAPIKey})
	series := benchSeries(500)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = c.compressSeries(series)
	}
}
