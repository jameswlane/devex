package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

var studioChannels = map[string]string{
	"2022": "https://aka.ms/vs/17/release/channel",
	"2026": "https://aka.ms/vs/18/stable/channel",
}
var (
	studioClient  = http.DefaultClient
	studioTimeout = 20 * time.Second
)

// The catalog informs the user. Only the locally derived ID goes to the installer.
func (vs VisualStudio) sdkNote(ctx context.Context, year string, offline bool) (string, error) {
	version := strings.TrimSuffix(vs.WindowsSDK, ".0")
	name := "Windows SDK " + version
	unchecked := "Could not check whether Microsoft still offers " + name + ": "
	if offline {
		return unchecked + "offline mode", nil
	}
	ctx, cancel := context.WithTimeout(ctx, studioTimeout)
	defer cancel()
	offers, err := offeredSDKs(ctx, studioChannels[year])
	if err != nil {
		return unchecked + err.Error(), nil
	}
	if unsupported, ok := offers[version]; ok {
		if unsupported {
			return name + " is out of support.", nil
		}
		return "", nil
	}

	versions := slices.Sorted(maps.Keys(offers))
	for i, v := range versions {
		if offers[v] {
			versions[i] += " (out of support)"
		}
	}
	return "", fmt.Errorf("%s is no longer offered for Visual Studio %s. Offered: %s", name, year, strings.Join(versions, ", "))
}

func readMicrosoftJSON(ctx context.Context, address string, limit int64, decode func(io.Reader) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil || req.URL.Scheme != "https" {
		return errors.New("expected an HTTPS URL")
	}
	client := *studioClient
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme != "https" || len(via) >= 10 {
			return errors.New("unsafe or excessive redirects")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return errors.New("response too large")
	}
	body := &io.LimitedReader{R: resp.Body, N: limit + 1}
	r := bufio.NewReader(body)
	if prefix, _ := r.Peek(3); bytes.Equal(prefix, []byte("\xef\xbb\xbf")) {
		_, _ = r.Discard(3)
	}
	err = decode(r)
	switch {
	case body.N == 0:
		return errors.New("response too large")
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return errors.New("invalid response")
	}
	return nil
}

func offeredSDKs(ctx context.Context, address string) (map[string]bool, error) {
	var channel struct {
		ChannelItems []struct {
			ID, Type string
			Payloads []struct{ URL string }
		}
	}
	err := readMicrosoftJSON(ctx, address, 1<<20, func(r io.Reader) error {
		raw, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &channel)
	})
	if err != nil {
		return nil, err
	}
	for _, item := range channel.ChannelItems {
		if item.Type == "Manifest" && item.ID == "Microsoft.VisualStudio.Manifests.VisualStudio" && len(item.Payloads) > 0 {
			offers := make(map[string]bool)
			err := readMicrosoftJSON(ctx, item.Payloads[0].URL, 64<<20, func(r io.Reader) error {
				return readCatalog(r, offers)
			})
			return offers, err
		}
	}
	return nil, errors.New("catalog URL missing")
}

var sdkComponent = regexp.MustCompile(`^Microsoft\.VisualStudio\.Component\.Windows1[01]SDK\.([0-9]{5})$`)

func readCatalog(r io.Reader, offers map[string]bool) error {
	d := jsontext.NewDecoder(r)
	if d.PeekKind() != '{' {
		return errors.New("expected a catalog object")
	}
	_, _ = d.ReadToken()
	for d.PeekKind() == '"' {
		key, err := d.ReadToken()
		if err != nil {
			return err
		}
		if key.String() == "packages" {
			err = readPackages(d, offers)
		} else {
			err = d.SkipValue()
		}
		if err != nil {
			return err
		}
	}
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	if _, err := d.ReadToken(); !errors.Is(err, io.EOF) || len(offers) == 0 {
		return errors.New("unexpected catalog contents")
	}
	return nil
}

func readPackages(d *jsontext.Decoder, offers map[string]bool) error {
	if d.PeekKind() != '[' {
		return errors.New("expected a packages array")
	}
	_, _ = d.ReadToken()
	for d.PeekKind() != ']' {
		raw, err := d.ReadValue()
		if err != nil {
			return err
		}
		var pkg struct {
			ID, Type     string
			OutOfSupport bool
		}
		if err := json.Unmarshal(raw, &pkg); err != nil {
			return err
		}
		if match := sdkComponent.FindStringSubmatch(pkg.ID); pkg.Type == "Component" && match != nil {
			offers["10.0."+match[1]] = pkg.OutOfSupport
		}
	}
	_, err := d.ReadToken()
	return err
}
