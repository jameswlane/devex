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

// Probe only the files named in the selected option: the download and the files
// it is checked with. An unavailable server doesn't rule out a cached file. Only
// an explicit missing file stops a switch.
func checkChannelDownloads(ctx context.Context, config map[string]any, downloads []sdk.PlannedDownload) error {
	if len(downloads) == 0 {
		return ctx.Err()
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return err
	}
	type source struct{ kind, url string }
	var files []source
	noCache := viper.GetBool("no-cache")
	for _, download := range downloads {
		if !noCache && sdk.ArtifactAvailableOffline(ctx, download.Verification) {
			continue
		}
		for _, file := range []source{
			{"download", download.URL},
			{"checksum file", download.Verification.ChecksumURL},
			{"signature", download.Verification.SignatureURL},
		} {
			quoted, _ := json.Marshal(file.url)
			if file.url != "" && bytes.Contains(raw, quoted) {
				files = append(files, file)
			}
		}
	}
	// All at once, so that a slow server doesn't use up the time of the others.
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	missing := make(chan error, len(files))
	for _, file := range files {
		go func() {
			status := downloadStatus(probe, file.url)
			if status == http.StatusNotFound || status == http.StatusGone {
				missing <- fmt.Errorf("%s unavailable (HTTP %d %s)", file.kind, status, http.StatusText(status))
				return
			}
			missing <- nil
		}()
	}
	for range files {
		if err := <-missing; err != nil {
			return err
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
