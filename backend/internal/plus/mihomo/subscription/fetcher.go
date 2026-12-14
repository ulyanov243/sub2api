package subscription

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

const (
	defaultFetchTimeout        = 45 * time.Second
	defaultResponseHeaderLimit = 15 * time.Second
	defaultMaxPayloadBytes     = 16 << 20
	defaultSubscriptionUA      = "clash-verge/v2.0.0"
)

// FetchResult is the network result before parsing and persistence.
type FetchResult struct {
	Payload     []byte
	ContentType string
	SHA256      string
}

// Fetcher retrieves subscription content using the shared HTTP client. The
// production constructor rejects private or loopback destinations and validates
// resolved IPs to avoid turning the subscription form into an SSRF primitive.
type Fetcher struct {
	client           *http.Client
	maxPayloadBytes  int64
	userAgent        string
	allowPrivateHost bool
}

func NewFetcher() (*Fetcher, error) {
	return newFetcher(false)
}

// NewFetcherForTest permits local httptest servers. It is intentionally kept
// separate from NewFetcher so production call sites cannot accidentally opt out
// of the destination safety checks.
func NewFetcherForTest() (*Fetcher, error) {
	return newFetcher(true)
}

func newFetcher(allowPrivateHosts bool) (*Fetcher, error) {
	client, err := httpclient.GetClient(httpclient.Options{
		Timeout:               defaultFetchTimeout,
		ResponseHeaderTimeout: defaultResponseHeaderLimit,
		ValidateResolvedIP:    !allowPrivateHosts,
		AllowPrivateHosts:     allowPrivateHosts,
	})
	if err != nil {
		return nil, fmt.Errorf("create subscription HTTP client: %w", err)
	}
	return &Fetcher{
		client:           client,
		maxPayloadBytes:  defaultMaxPayloadBytes,
		userAgent:        defaultSubscriptionUA,
		allowPrivateHost: allowPrivateHosts,
	}, nil
}

func (f *Fetcher) Fetch(ctx context.Context, rawURL string) (FetchResult, error) {
	if f == nil || f.client == nil {
		return FetchResult{}, fmt.Errorf("subscription fetcher is not initialized")
	}

	validatedURL, err := urlvalidator.ValidateHTTPURL(rawURL, f.allowPrivateHost, urlvalidator.ValidationOptions{
		AllowPrivate: f.allowPrivateHost,
	})
	if err != nil {
		return FetchResult{}, fmt.Errorf("invalid subscription URL")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, validatedURL, nil)
	if err != nil {
		return FetchResult{}, fmt.Errorf("create subscription request")
	}
	req.Header.Set("User-Agent", f.userAgent)
	resp, err := f.client.Do(req)
	if err != nil {
		return FetchResult{}, fmt.Errorf("fetch subscription failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return FetchResult{}, fmt.Errorf("subscription endpoint returned HTTP %d", resp.StatusCode)
	}

	maxBytes := f.maxPayloadBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxPayloadBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return FetchResult{}, fmt.Errorf("read subscription response")
	}
	if int64(len(body)) > maxBytes {
		return FetchResult{}, fmt.Errorf("subscription response exceeds %d bytes", maxBytes)
	}

	contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	return FetchResult{
		Payload:     body,
		ContentType: contentType,
		SHA256:      PayloadSHA256(body),
	}, nil
}
