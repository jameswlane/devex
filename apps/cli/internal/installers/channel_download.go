package installers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"
)

// Probe only downloads named in the selected option. An unavailable server
// doesn't rule out a cached file. Only an explicit missing file stops a switch.
func checkChannelDownloads(ctx context.Context, config map[string]any, downloads []sdk.PlannedDownload) error {
	if len(downloads) == 0 {
		return ctx.Err()
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return err
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	noCache := viper.GetBool("no-cache")
	for _, download := range downloads {
		quoted, _ := json.Marshal(download.URL)
		if !bytes.Contains(raw, quoted) {
			continue
		}
		if !noCache && sdk.ArtifactAvailableOffline(ctx, download.Verification) {
			continue
		}
		status := downloadStatus(probe, download.URL)
		if status == http.StatusNotFound || status == http.StatusGone {
			return fmt.Errorf("download unavailable (HTTP %d %s)", status, http.StatusText(status))
		}
	}
	return ctx.Err()
}

func downloadStatus(ctx context.Context, raw string) int {
	// Without its credentials or query, a URL can name something else.
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" {
		return 0
	}
	status := probeDownload(ctx, http.MethodHead, u)
	switch status {
	case http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusGone, http.StatusNotImplemented:
		return probeDownload(ctx, http.MethodGet, u)
	}
	return status
}

var downloadProbeClient = &http.Client{
	Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.User != nil || req.URL.RawQuery != "" {
			return http.ErrUseLastResponse
		}
		req.Header.Del("Referer")
		return nil
	},
}

func probeDownload(ctx context.Context, method string, u *url.URL) int {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return 0
	}
	if method == http.MethodGet {
		req.Header.Set("Range", "bytes=0-0")
	}
	resp, err := downloadProbeClient.Do(req)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}
