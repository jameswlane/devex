package sdktest

import (
	"io"
	"net/http"
	"strings"
)

// Artifacts serves only the files in the map, without contacting a real server.
type Artifacts map[string]string

func (s Artifacts) RoundTrip(req *http.Request) (*http.Response, error) {
	content, ok := s[req.URL.String()]
	status := http.StatusOK
	if !ok {
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(content)), Request: req}, nil
}

func (s Artifacts) Serve(t TestingT) {
	previous := http.DefaultTransport
	http.DefaultTransport = s
	t.Cleanup(func() { http.DefaultTransport = previous })
}
