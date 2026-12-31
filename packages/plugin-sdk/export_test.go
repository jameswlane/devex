package sdk

import (
	"os"
	"path/filepath"
)

// ValidatePluginName lets the specs check plugin names directly.
var ValidatePluginName = validatePluginName

// NewDownloader makes a downloader that checks checksums, as the CLI's does.
func NewDownloader(registryURL, pluginDir string) *Downloader {
	dirs, _ := ResolvePaths()
	return NewSecureDownloader(DownloaderConfig{
		RegistryURL:     registryURL,
		PluginDir:       pluginDir,
		CacheDir:        filepath.Join(dirs.Cache, "plugins"),
		VerifyChecksums: true,
		Strategy:        ContinueOnError,
	})
}

// ExtractPayload extracts the plugin executable in payloadPath to destPath.
func ExtractPayload(payloadPath, destPath, pluginName, goos string) (PayloadFormat, error) {
	payload, err := os.Open(payloadPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = payload.Close() }()
	out, err := os.Create(destPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = out.Close() }()
	return extractPluginExecutableTo(payload, out, pluginName, goos)
}

// Len returns how many entries the cache holds, expired ones included.
func (c *MemoryCache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.items)
}

// ExportVerifyPluginSignature exports unexported verifyPluginSignature for testing
func (d *Downloader) ExportVerifyPluginSignature(pluginPath, downloadURL string) error {
	return d.verifyPluginSignature(pluginPath, downloadURL)
}

// ExportVerifyWithSystemGPG exports unexported verifyWithSystemGPG for testing
func (d *Downloader) ExportVerifyWithSystemGPG(pluginPath, signatureURL string) error {
	return d.verifyWithSystemGPG(pluginPath, signatureURL)
}
