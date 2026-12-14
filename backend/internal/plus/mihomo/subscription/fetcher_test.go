package subscription

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFetcherUsesClashUserAgentAndReturnsDigest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, defaultSubscriptionUA, r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = w.Write([]byte("proxies: []\nrules: []\n"))
	}))
	defer server.Close()

	fetcher, err := NewFetcherForTest()
	require.NoError(t, err)
	result, err := fetcher.Fetch(context.Background(), server.URL)
	require.NoError(t, err)
	require.Equal(t, "text/yaml", result.ContentType)
	require.Equal(t, PayloadSHA256(result.Payload), result.SHA256)
}

func TestFetcherDoesNotReturnSubscriptionURLInErrors(t *testing.T) {
	fetcher, err := NewFetcher()
	require.NoError(t, err)
	secretURL := "http://127.0.0.1:1/sub?token=secret-token"
	_, err = fetcher.Fetch(context.Background(), secretURL)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "secret-token")
	require.NotContains(t, err.Error(), secretURL)
}

func TestFetcherRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 32)))
	}))
	defer server.Close()

	fetcher, err := NewFetcherForTest()
	require.NoError(t, err)
	fetcher.maxPayloadBytes = 8
	_, err = fetcher.Fetch(context.Background(), server.URL)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds")
}
