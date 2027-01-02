package sdk

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ArtifactVerification describes download integrity metadata. Optional metadata
// is checked whenever supplied; required policy needs a digest, a checksum file,
// or a signature and a local trusted public key. A checksum file from the
// artifact's own server shows that the download is complete, not who made it.
// Consent is a separate policy.
type ArtifactVerification struct {
	Policy        string `json:"policy,omitempty" yaml:"policy,omitempty" mapstructure:"policy" devex:"enum=optional|required,description=required refuses an artifact without a checksum or signature"`
	SHA256        string `json:"sha256,omitempty" yaml:"sha256,omitempty" mapstructure:"sha256" devex:"description=Expected SHA256 digest of the artifact"`
	ChecksumURL   string `json:"checksum_url,omitempty" yaml:"checksum_url,omitempty" mapstructure:"checksum_url" devex:"source=url,description=HTTPS URL of a checksum file the vendor publishes for the artifact"`
	SignatureURL  string `json:"signature_url,omitempty" yaml:"signature_url,omitempty" mapstructure:"signature_url" devex:"source=url,description=URL of the artifact's detached signature"`
	PublicKeyPath string `json:"public_key,omitempty" yaml:"public_key,omitempty" mapstructure:"public_key" devex:"source=key,description=Local public key the signature is verified with"`
	Fingerprint   string `json:"fingerprint,omitempty" yaml:"fingerprint,omitempty" mapstructure:"fingerprint" devex:"description=Expected fingerprint of the signing key"`
}

// VerificationResult distinguishes checks actually performed from skipped checks.
type VerificationResult struct {
	ChecksumVerified  bool
	SignatureVerified bool
	// Checksum is the digest the artifact matched, as "sha256:<hex>" or
	// "sha512:<hex>". It is the one from the checksum file when there is one.
	Checksum string
}

// checksumDetail is the change detail that carries VerificationResult.Checksum.
const checksumDetail = "checksum"

// Detail returns what an install's change reports about its artifact, for
// DevEx to keep in the install record. It is nil without a checksum.
func (r VerificationResult) Detail() map[string]any {
	if r.Checksum == "" {
		return nil
	}
	return map[string]any{checksumDetail: r.Checksum}
}

// InstalledChecksum returns the checksum that the artifact of result matched,
// or "" when it had none.
func InstalledChecksum(result Result) string {
	for _, change := range result.Changes {
		if checksum, ok := change.Detail[checksumDetail].(string); ok {
			return checksum
		}
	}
	return ""
}

// VerifyArtifact checks the exact file that will be installed or executed. A
// checksum file must list it under its own file name.
func VerifyArtifact(ctx context.Context, path string, metadata ArtifactVerification) (VerificationResult, error) {
	published, err := resolveChecksum(ctx, filepath.Base(path), metadata)
	if err != nil {
		return VerificationResult{}, err
	}
	return verifyArtifact(ctx, path, metadata, published)
}

// verifyArtifact is VerifyArtifact with the checksum already fetched from
// metadata.ChecksumURL, or nil when there is none.
func verifyArtifact(ctx context.Context, path string, metadata ArtifactVerification, published *artifactChecksum) (VerificationResult, error) {
	result := VerificationResult{}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if metadata.Policy != "" && metadata.Policy != "optional" && metadata.Policy != "required" {
		return result, fmt.Errorf("unknown verification policy %q", metadata.Policy)
	}
	if metadata.Policy == "required" && metadata.SHA256 == "" && metadata.ChecksumURL == "" && metadata.SignatureURL == "" {
		return result, fmt.Errorf("required verification metadata is missing")
	}
	if metadata.SHA256 != "" {
		pinned, err := sha256Checksum(strings.ToLower(strings.TrimPrefix(metadata.SHA256, "sha256:")))
		if err != nil {
			return result, err
		}
		if err := pinned.matches(path); err != nil {
			return result, err
		}
		result.ChecksumVerified, result.Checksum = true, pinned.String()
	}
	if published != nil {
		if err := published.matches(path); err != nil {
			return result, err
		}
		result.ChecksumVerified, result.Checksum = true, published.String()
	}
	if metadata.SignatureURL != "" {
		verifier := NewGPGVerifier()
		verifier.SetExpectedFingerprint(metadata.Fingerprint)
		if builtIn := builtInTrustKey(metadata); builtIn != nil {
			if err := verifier.LoadPublicKeyData(builtIn); err != nil {
				return result, err
			}
		} else {
			if metadata.PublicKeyPath == "" || strings.Contains(metadata.PublicKeyPath, "://") {
				return result, fmt.Errorf("signature verification requires a local trusted public key")
			}
			if err := verifier.LoadPublicKey(metadata.PublicKeyPath); err != nil {
				return result, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadata.SignatureURL, nil)
		if err != nil {
			return result, err
		}
		response, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			return result, err
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			return result, fmt.Errorf("signature unavailable: HTTP %d", response.StatusCode)
		}
		signature, err := os.CreateTemp("", "devex-signature-*")
		if err != nil {
			return result, err
		}
		defer func() { _ = os.Remove(signature.Name()) }()
		_, copyErr := io.Copy(signature, io.LimitReader(response.Body, 1024*1024))
		closeErr := signature.Close()
		if copyErr != nil {
			return result, copyErr
		}
		if closeErr != nil {
			return result, closeErr
		}
		if err := verifier.VerifySignature(path, signature.Name()); err != nil {
			return result, err
		}
		result.SignatureVerified = true
	}
	return result, ctx.Err()
}

// VerificationFromOptions applies the integrity keys of a request item's
// options (the --key=value flags that Arguments encodes, parsed by
// ParseFlagArgs) on top of base, and validates the result. One metadata set
// applies to one artifact, preventing accidental pin reuse.
func VerificationFromOptions(base ArtifactVerification, options map[string]any) (ArtifactVerification, error) {
	metadata := base
	for key, value := range options {
		text, ok := value.(string)
		if !ok {
			continue
		}
		switch key {
		case "verification_policy":
			metadata.Policy = text
		case "sha256":
			metadata.SHA256 = text
		case "checksum_url":
			metadata.ChecksumURL = text
		case "signature_url":
			metadata.SignatureURL = text
		case "public_key":
			metadata.PublicKeyPath = text
		case "signer_fingerprint":
			metadata.Fingerprint = text
		}
	}
	if metadata.Policy != "" && metadata.Policy != "required" && metadata.Policy != "optional" {
		return metadata, fmt.Errorf("unknown verification policy %q", metadata.Policy)
	}
	if metadata.ChecksumURL != "" {
		if _, err := parseChecksumURL(metadata.ChecksumURL); err != nil {
			return metadata, err
		}
	}
	return metadata, nil
}

// Checks names the configured checks alongside a mandatory platform check
// without printing potentially sensitive URLs or key paths.
func (m ArtifactVerification) Checks(platform string) string {
	checks := []string{platform}
	if m.SHA256 != "" {
		checks = append(checks, "SHA256")
	}
	if m.ChecksumURL != "" {
		checks = append(checks, "published checksum")
	}
	if m.SignatureURL != "" {
		checks = append(checks, "OpenPGP signature")
	}
	return strings.Join(checks, " and ")
}

// Arguments encodes metadata as inline --key=value flags for a plugin request.
func (m ArtifactVerification) Arguments() []string {
	var args []string
	for _, entry := range [][2]string{{"--verification-policy", m.Policy}, {"--sha256", m.SHA256}, {"--checksum-url", m.ChecksumURL}, {"--signature-url", m.SignatureURL}, {"--public-key", m.PublicKeyPath}, {"--signer-fingerprint", m.Fingerprint}} {
		if entry[1] != "" {
			args = append(args, entry[0]+"="+entry[1])
		}
	}
	return args
}

// CopyCachedArtifact copies a cached artifact into a plugin-owned file.
// The plugin must still call VerifyArtifact before execution or installation.
func CopyCachedArtifact(ctx context.Context, source, destination string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
