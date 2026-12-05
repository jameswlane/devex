package sdk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// ArtifactVerification describes independently pinned download integrity metadata.
// Optional metadata is checked whenever supplied; required policy needs a digest
// or a signature and a local trusted public key. Consent is a separate policy.
type ArtifactVerification struct {
	CachedPath    string `json:"-" yaml:"-" mapstructure:"-"`
	Policy        string `json:"policy" yaml:"policy" mapstructure:"policy"`
	SHA256        string `json:"sha256" yaml:"sha256" mapstructure:"sha256"`
	SignatureURL  string `json:"signature_url" yaml:"signature_url" mapstructure:"signature_url"`
	PublicKeyPath string `json:"public_key" yaml:"public_key" mapstructure:"public_key"`
	Fingerprint   string `json:"fingerprint" yaml:"fingerprint" mapstructure:"fingerprint"`
}

// VerificationResult distinguishes checks actually performed from skipped checks.
type VerificationResult struct {
	ChecksumVerified  bool
	SignatureVerified bool
}

// VerifyArtifact checks the exact file that will be installed or executed.
func VerifyArtifact(ctx context.Context, path string, metadata ArtifactVerification) (VerificationResult, error) {
	result := VerificationResult{}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if metadata.Policy != "" && metadata.Policy != "optional" && metadata.Policy != "required" {
		return result, fmt.Errorf("unknown verification policy %q", metadata.Policy)
	}
	if metadata.Policy == "required" && metadata.SHA256 == "" && metadata.SignatureURL == "" {
		return result, fmt.Errorf("required verification metadata is missing")
	}
	if metadata.SHA256 != "" {
		expected := strings.ToLower(strings.TrimPrefix(metadata.SHA256, "sha256:"))
		decoded, err := hex.DecodeString(expected)
		if err != nil || len(decoded) != sha256.Size {
			return result, fmt.Errorf("invalid SHA256 digest")
		}
		file, err := os.Open(path)
		if err != nil {
			return result, err
		}
		defer func() { _ = file.Close() }()
		hash := sha256.New()
		if _, err := io.Copy(hash, file); err != nil {
			return result, err
		}
		if hex.EncodeToString(hash.Sum(nil)) != expected {
			return result, fmt.Errorf("artifact checksum mismatch")
		}
		result.ChecksumVerified = true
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
		case "artifact_path":
			metadata.CachedPath = text
		case "verification_policy":
			metadata.Policy = text
		case "sha256":
			metadata.SHA256 = text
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
	if metadata.CachedPath != "" && metadata.SHA256 == "" {
		return metadata, fmt.Errorf("artifact_path requires a pinned sha256")
	}
	return metadata, nil
}

// Arguments encodes metadata as inline --key=value flags for a plugin request.
func (m ArtifactVerification) Arguments() []string {
	var args []string
	for _, entry := range [][2]string{{"--artifact-path", m.CachedPath}, {"--verification-policy", m.Policy}, {"--sha256", m.SHA256}, {"--signature-url", m.SignatureURL}, {"--public-key", m.PublicKeyPath}, {"--signer-fingerprint", m.Fingerprint}} {
		if entry[1] != "" {
			args = append(args, entry[0]+"="+entry[1])
		}
	}
	return args
}

// CopyCachedArtifact copies a CLI-owned artifact into a plugin-owned file.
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
