package status

import (
	"context"
	"io"
	"net/http"
	"time"
)

const (
	statusProbeTimeout      = 5 * time.Second
	maxStatusProbeBodyBytes = 1 << 20
)

var statusHTTPClient = &http.Client{
	Timeout: statusProbeTimeout,
	// Match curl without -L: inspect the first response without following redirects.
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// probeHTTPGet performs a single HTTP GET bound by ctx, statusProbeTimeout, and
// maxStatusProbeBodyBytes, without following redirects.
func probeHTTPGet(ctx context.Context, url string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := statusHTTPClient.Do(req) //nolint:gosec // local service probe URLs are fixed package defaults (overridden only in tests)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxStatusProbeBodyBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}
