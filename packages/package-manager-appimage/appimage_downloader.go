package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// installAppImage downloads and installs an AppImage. With skipIdentical it
// leaves an installed file that already has the downloaded bytes alone and
// reports replaced as false.
func (p *AppimagePlugin) installAppImage(ctx context.Context, downloadURL, binaryName, installLocation string, verification sdk.ArtifactVerification, fetch sdk.ArtifactFetchOptions, skipIdentical bool) (verified sdk.VerificationResult, replaced bool, err error) {
	homeDir := os.Getenv("HOME")
	var installDir string

	// Determine installation directory
	switch installLocation {
	case "gui":
		installDir = filepath.Join(homeDir, "Applications")
	case "cli":
		installDir = filepath.Join(homeDir, ".local", "bin")
	default:
		installDir = filepath.Join(homeDir, "Applications")
	}

	// A failed install takes the folders it created away again. Remove keeps a
	// folder that has files in it.
	created := missingFolders(installDir)
	defer func() {
		if err != nil {
			for _, dir := range created {
				_ = os.Remove(dir)
			}
		}
	}()

	// Create installation directory if it doesn't exist
	if err := os.MkdirAll(installDir, 0o755); err != nil { // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated
		return verified, false, fmt.Errorf("failed to create installation directory: %w", err)
	}

	binaryPath := filepath.Join(installDir, binaryName)
	temporary, err := os.CreateTemp(installDir, ".devex-appimage-*")
	if err != nil {
		return verified, false, err
	}
	_ = temporary.Close()
	defer func() { _ = os.Remove(temporary.Name()) }() // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated

	p.logger.Printf("Downloading AppImage to: %s\n", binaryPath)

	verified, err = sdk.FetchArtifact(ctx, downloadURL, temporary.Name(), verification, fetch, func(ctx context.Context, source, destination string) error {
		if err := p.validateURLAccessibility(ctx, source); err != nil {
			return fmt.Errorf("URL validation failed: %w", err)
		}
		if err := p.downloadFile(ctx, source, destination); err != nil {
			return fmt.Errorf("failed to download AppImage: %w", err)
		}
		return nil
	})
	if err != nil {
		return verified, false, err
	}
	fmt.Fprintf(os.Stderr, "Download verification: checksum=%t signature=%t (false means skipped)\n", verified.ChecksumVerified, verified.SignatureVerified)
	if skipIdentical {
		same, err := sameContent(temporary.Name(), binaryPath)
		if err != nil {
			return verified, false, fmt.Errorf("failed to compare the download with %s: %w", binaryPath, err)
		}
		if same {
			return verified, false, nil
		}
	}

	// The download becomes executable before it takes the old file's name, so
	// a failure at any step leaves the old AppImage working.
	if err := os.Chmod(temporary.Name(), 0o755); err != nil { // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated
		return verified, false, fmt.Errorf("failed to set permissions on AppImage: %w", err)
	}
	if err := os.Rename(temporary.Name(), binaryPath); err != nil { // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated
		return verified, false, err
	}

	// Create desktop entry for GUI apps
	if installLocation == "gui" {
		if err := p.createDesktopEntry(binaryName, binaryPath); err != nil {
			p.logger.Warning("Failed to create desktop entry: %v", err)
			// Non-fatal error
		}
	}

	return verified, true, nil
}

// missingFolders lists dir and its parents that don't exist, deepest first.
func missingFolders(dir string) []string {
	var missing []string
	for {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) { // #nosec G703 -- only checks that the user's own Applications or .local/bin folder exists
			return missing
		}
		missing = append(missing, dir)
		parent := filepath.Dir(dir)
		if parent == dir {
			return missing
		}
		dir = parent
	}
}

// sameContent reports whether installed exists and holds the same bytes as
// download.
func sameContent(download, installed string) (bool, error) {
	info, err := os.Stat(installed) // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fresh, err := os.Stat(download); err != nil || fresh.Size() != info.Size() { // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated
		return false, err
	}
	a, err := fileDigest(download)
	if err != nil {
		return false, err
	}
	b, err := fileDigest(installed)
	return err == nil && a == b, err
}

func fileDigest(path string) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := os.Open(path) // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated
	if err != nil {
		return digest, err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return digest, err
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

// downloadFile downloads a file from URL to local path
func (p *AppimagePlugin) downloadFile(ctx context.Context, url, filepath string) error {
	if err := p.validateURL(url); err != nil {
		return err
	}
	client := p.urlClient(5 * time.Minute)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("failed to create download request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to download file: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bad status: %s", resp.Status)
	}

	out, err := os.Create(filepath)
	if err != nil {
		return fmt.Errorf("failed to create file: %w", err)
	}
	defer func() { _ = out.Close() }()

	_, err = io.Copy(out, resp.Body)
	if err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}

	return nil
}

// urlClient applies the same URL policy to probes, downloads, and every redirect.
func (p *AppimagePlugin) urlClient(timeout time.Duration) *http.Client {
	return &http.Client{Transport: sdk.ArtifactTransport{},
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			return p.validateURL(req.URL.String())
		},
	}
}

// validateURLAccessibility checks reachability, not artifact content or integrity.
func (p *AppimagePlugin) validateURLAccessibility(ctx context.Context, downloadURL string) error {
	if err := p.validateURL(downloadURL); err != nil {
		return err
	}
	client := p.urlClient(30 * time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, downloadURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request for URL validation: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("URL is not accessible: %w (hint: check internet connection and URL validity)", err)
	}
	if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		_ = resp.Body.Close()
		// Probe one byte at the final URL; a server may ignore Range and return
		// 200, so never read the body of this accessibility-only request.
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, resp.Request.URL.String(), nil)
		if err != nil {
			return fmt.Errorf("failed to create fallback request: %w", err)
		}
		req.Header.Set("Range", "bytes=0-0")
		resp, err = client.Do(req)
		if err != nil {
			return fmt.Errorf("URL is not accessible: %w", err)
		}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("URL returned status %d: %s (hint: check if the download link is valid)", resp.StatusCode, resp.Status)
	}
	return nil
}
