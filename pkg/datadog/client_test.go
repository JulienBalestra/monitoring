package datadog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
	assert.True(t, isPermanent(&statusError{statusCode: http.StatusForbidden}))
	assert.False(t, isPermanent(&statusError{statusCode: http.StatusNotFound}))
	assert.False(t, isPermanent(&statusError{statusCode: http.StatusServiceUnavailable}))
	assert.False(t, isPermanent(context.DeadlineExceeded))
}
