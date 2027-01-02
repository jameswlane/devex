package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// checkURL accepts an HTTPS address of a file this plugin can install.
func (i VendorItem) checkURL() error {
	raw := i.URL
	if raw == "" {
		return errors.New("url is missing")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("url is not a valid address")
	}
	if err := checkOrigin(parsed); err != nil {
		return err
	}
	if i.Format != "" && i.Format != "exe" && i.Format != "msi" {
		return errors.New("format must be exe or msi")
	}
	// A version such as latest-1.2 also looks like it has an extension.
	if i.Format != "" && installerFile(path.Ext(parsed.Path)) {
		return errors.New("format is only for addresses that do not name a .dmg, .pkg, .exe or .msi file")
	}
	if installerFile(i.kind()) {
		return nil
	}
	return fmt.Errorf("%s must name a .dmg, .pkg, .exe or .msi file", sdk.ShownURL(raw))
}

func installerFile(extension string) bool {
	switch strings.ToLower(extension) {
	case ".dmg", ".pkg", ".exe", ".msi":
		return true
	}
	return false
}

// checkOrigin applies to the configured address and to every redirect.
// sdk.ArtifactTransport refuses private addresses.
func checkOrigin(address *url.URL) error {
	if address.Scheme != "https" || address.Hostname() == "" {
		return fmt.Errorf("vendor downloads need an https address, not %s", sdk.ShownURL(address.String()))
	}
	return nil
}

// downloadTo returns a downloader that reports its progress for item.
func downloadTo(cc *sdk.CommandContext, item string) sdk.ArtifactDownloader {
	return func(ctx context.Context, source, destination string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			return fmt.Errorf("download %s: %w", sdk.ShownURL(source), err)
		}
		client := &http.Client{Transport: sdk.ArtifactTransport{}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return checkOrigin(req.URL)
		}}
		resp, err := client.Do(req)
		if err != nil {
			if detail, ok := errors.AsType[*url.Error](err); ok {
				err = detail.Err // without the address, which can carry credentials
			}
			if strings.Contains(err.Error(), "Location header") { // net/http quotes the address in it
				err = errors.New("the server sent an invalid redirect")
			}
			return fmt.Errorf("download %s: %w", sdk.ShownURL(source), err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("download %s: the server answered %s", sdk.ShownURL(source), resp.Status)
		}
		file, err := os.OpenFile(destination, os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // A file this plugin just created.
		if err != nil {
			return err
		}
		size := ""
		if resp.ContentLength > 0 {
			size = fmt.Sprintf(" (%d MB)", max(1, resp.ContentLength>>20))
		}
		cc.Progress(item, "Downloading "+sdk.ShownURL(source)+size, 0)
		_, err = io.Copy(&progressWriter{file: file, total: resp.ContentLength, report: func(percent int) {
			cc.Progress(item, fmt.Sprintf("Downloaded %d%%", percent), percent)
		}}, resp.Body)
		if err := cmp.Or(err, file.Close()); err != nil {
			return fmt.Errorf("download %s: %w", sdk.ShownURL(source), err)
		}
		return nil
	}
}

// progressWriter reports every tenth of a download whose size is known.
type progressWriter struct {
	file           io.Writer
	total, written int64
	report         func(percent int)
}

func (w *progressWriter) Write(data []byte) (int, error) {
	n, err := w.file.Write(data)
	before := w.written
	w.written += int64(n)
	if w.total > 0 {
		if step := w.written * 10 / w.total; step > before*10/w.total {
			w.report(int(step) * 10)
		}
	}
	return n, err
}

// checksumOf returns the digest of path in the form of like, a
// sdk.VerificationResult.Checksum, or as sha256 when like is empty.
func checksumOf(path, like string) (string, error) {
	kind, sum := "sha256", sha256.New()
	if strings.HasPrefix(like, "sha512:") {
		kind, sum = "sha512", sha512.New()
	}
	file, err := os.Open(path) //nolint:gosec // The download this plugin checks.
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return kind + ":" + hex.EncodeToString(sum.Sum(nil)), nil
}

// unchanged fails when path no longer holds the bytes that passed the checksum.
func unchanged(path, checksum string) error {
	got, err := checksumOf(path, checksum)
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, checksum) {
		return errors.New("nothing was installed: another program changed the download after DevEx checked it")
	}
	return nil
}

// compareVersions compares dotted versions by number, so 4.9 is older than
// 4.10 and 4.103.0 equals 4.103. A fourth number is a build number, which
// only counts when both have one: Docker's installer says 4.103.0.249122, and
// Windows lists the installed application as 4.103.0. Text after the numbers, as
// in 2.5.0-beta.2, has no order of its own: ok is false when only that differs,
// or when one has no numbers. Text that both start with, as in go1.27.5, doesn't
// count.
func compareVersions(a, b string) (order int, ok bool) {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if prefix := a[:max(0, strings.IndexAny(a, "0123456789"))]; strings.HasPrefix(b, prefix) {
		a, b = a[len(prefix):], b[len(prefix):]
	}
	a, suffixA := splitVersion(a)
	b, suffixB := splitVersion(b)
	if order, ok = compareNumbers(a, b); order == 0 && suffixA != suffixB {
		return 0, false
	}
	return order, ok
}

func splitVersion(version string) (numbers, suffix string) {
	if end := strings.IndexFunc(version, func(r rune) bool { return r != '.' && (r < '0' || r > '9') }); end >= 0 {
		return version[:end], version[end:]
	}
	return version, ""
}

func compareNumbers(a, b string) (order int, ok bool) {
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	oneBuild := (len(left) == 4) != (len(right) == 4)
	for i := range max(len(left), len(right)) {
		x, okX := versionPart(left, i)
		y, okY := versionPart(right, i)
		if !okX || !okY {
			return 0, false
		}
		if order == 0 && (i != 3 || !oneBuild) {
			order = cmp.Or(cmp.Compare(len(x), len(y)), strings.Compare(x, y))
		}
	}
	return order, true
}

// versionPart returns part i without leading zeros, so longer means larger.
func versionPart(parts []string, i int) (string, bool) {
	if i >= len(parts) {
		return "", true
	}
	if parts[i] == "" || strings.Trim(parts[i], "0123456789") != "" {
		return "", false
	}
	return strings.TrimLeft(parts[i], "0"), true
}
