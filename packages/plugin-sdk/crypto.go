package sdk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	openpgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// Common typed errors for plugin signature verification
var (
	// ErrNoPublicKey is returned when signature verification is enabled but no public key is configured.
	ErrNoPublicKey = errors.New("no public key configured for signature verification")

	// ErrSignerMismatch is returned when the signature was made by a key other than the expected signer fingerprint.
	ErrSignerMismatch = errors.New("signature signer does not match expected fingerprint")

	// ErrSignatureMismatch is returned when a signature from a trusted key does
	// not match the downloaded artifact bytes (for example, when a vendor
	// publishes a new release between downloading the artifact and its signature).
	ErrSignatureMismatch = errors.New("signature does not match the artifact")
)

// GPGVerifier handles GPG signature verification for plugins
type GPGVerifier struct {
	publicKeyRing       openpgp.EntityList
	expectedFingerprint string
}

// NewGPGVerifier creates a new GPG verifier
func NewGPGVerifier() *GPGVerifier {
	return &GPGVerifier{}
}

// SetExpectedFingerprint sets the expected fingerprint for the signer
func (v *GPGVerifier) SetExpectedFingerprint(fingerprint string) {
	v.expectedFingerprint = strings.ToUpper(strings.ReplaceAll(fingerprint, " ", ""))
}

// LoadPublicKey loads a public key from file or URL
func (v *GPGVerifier) LoadPublicKey(keyPath string) error {
	var keyData []byte
	var err error

	if strings.HasPrefix(keyPath, "http://") || strings.HasPrefix(keyPath, "https://") {
		// Download key from URL
		keyData, err = v.downloadKey(keyPath)
	} else {
		// Read key from file
		keyData, err = os.ReadFile(keyPath)
	}

	if err != nil {
		return fmt.Errorf("failed to load public key: %w", err)
	}
	return v.LoadPublicKeyData(keyData)
}

// LoadPublicKeyData loads an armored or binary public key from memory.
func (v *GPGVerifier) LoadPublicKeyData(keyData []byte) error {
	// Try to parse as armored key first
	block, err := armor.Decode(bytes.NewReader(keyData))
	if err == nil {
		// Armored key
		entities, err := openpgp.ReadEntity(packet.NewReader(block.Body))
		if err != nil {
			return fmt.Errorf("failed to parse armored public key: %w", err)
		}
		v.publicKeyRing = append(v.publicKeyRing, entities)
	} else {
		// Try as binary key
		entities, err := openpgp.ReadEntity(packet.NewReader(bytes.NewReader(keyData)))
		if err != nil {
			return fmt.Errorf("failed to parse binary public key: %w", err)
		}
		v.publicKeyRing = append(v.publicKeyRing, entities)
	}

	return nil
}

// VerifySignature verifies a GPG signature for a file
func (v *GPGVerifier) VerifySignature(filePath, signaturePath string) error {
	if len(v.publicKeyRing) == 0 {
		return fmt.Errorf("no public keys loaded for verification")
	}

	// Read the file to be verified
	file, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open file for verification: %w", err)
	}
	defer func() { _ = file.Close() }()

	// Read the signature file
	sigData, err := os.ReadFile(signaturePath)
	if err != nil {
		return fmt.Errorf("failed to read signature file: %w", err)
	}

	// Try to parse as armored signature
	var sigReader io.Reader = bytes.NewReader(sigData)

	if block, err := armor.Decode(bytes.NewReader(sigData)); err == nil {
		sigReader = block.Body
	}

	// Verify the signature. Some vendors (for example mise's install.sh.sig)
	// publish an OpenPGP signed message instead of a detached signature; accept
	// it only when its signed content is byte-for-byte the artifact.
	signer, err := openpgp.CheckDetachedSignature(v.publicKeyRing, file, sigReader, nil)
	if err != nil {
		// The library names the signer when the signature matches the file but
		// is refused for another reason, such as its age.
		matches := signer != nil
		var messageErr error
		signer, messageErr = v.checkSignedMessage(filePath, sigData)
		if errors.Is(messageErr, errNotSignedMessage) {
			if _, ok := errors.AsType[openpgperrors.SignatureError](err); ok && !matches {
				return fmt.Errorf("signature verification failed: %w: %w", ErrSignatureMismatch, err)
			}
			return fmt.Errorf("signature verification failed: %w", err)
		}
		if messageErr != nil {
			if errors.Is(messageErr, ErrSignerMismatch) {
				return messageErr
			}
			return fmt.Errorf("signature verification failed: %w", messageErr)
		}
	}
	if signer == nil {
		return fmt.Errorf("signature verification failed: no signer found")
	}

	return v.checkSignerFingerprint(signer)
}

func (v *GPGVerifier) checkSignerFingerprint(signer *openpgp.Entity) error {
	if v.expectedFingerprint != "" {
		signerFP := strings.ToUpper(fmt.Sprintf("%X", signer.PrimaryKey.Fingerprint))
		expectedFP := strings.ToUpper(strings.ReplaceAll(v.expectedFingerprint, " ", ""))
		if signerFP != expectedFP {
			return fmt.Errorf("%w: expected %s, got %s", ErrSignerMismatch, expectedFP, signerFP)
		}
	}
	return nil
}

// errNotSignedMessage means the signature is not an OpenPGP signed message.
var errNotSignedMessage = errors.New("not an OpenPGP signed message")

// maxSignedMessageSize bounds the content of a signed-message signature.
const maxSignedMessageSize = 1024 * 1024

// checkSignedMessage verifies a non-detached OpenPGP signed message and
// requires its literal content to equal the artifact at filePath.
func (v *GPGVerifier) checkSignedMessage(filePath string, sigData []byte) (*openpgp.Entity, error) {
	var reader io.Reader = bytes.NewReader(sigData)
	if block, err := armor.Decode(bytes.NewReader(sigData)); err == nil {
		reader = block.Body
	}
	message, err := openpgp.ReadMessage(reader, v.publicKeyRing, nil, nil)
	if err != nil || message.IsEncrypted || !message.IsSigned {
		return nil, errNotSignedMessage
	}
	content, err := io.ReadAll(io.LimitReader(message.UnverifiedBody, maxSignedMessageSize+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxSignedMessageSize {
		return nil, errors.New("signed message content is too large")
	}
	if message.SignatureError != nil {
		return nil, message.SignatureError
	}
	if message.SignedBy == nil || message.SignedBy.Entity == nil {
		return nil, errors.New("signed message has no trusted signer")
	}
	if err := v.checkSignerFingerprint(message.SignedBy.Entity); err != nil {
		return nil, err
	}
	artifact, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(content, artifact) {
		return nil, fmt.Errorf("%w: signed content does not match the artifact", ErrSignatureMismatch)
	}
	return message.SignedBy.Entity, nil
}

// VerifySignatureFromURL downloads and verifies a signature from a URL
func (v *GPGVerifier) VerifySignatureFromURL(filePath, signatureURL string) error {
	// Download signature
	sigData, err := v.downloadSignature(signatureURL)
	if err != nil {
		return fmt.Errorf("failed to download signature: %w", err)
	}

	// Create temporary signature file
	tempSig, err := os.CreateTemp("", "plugin-sig-*.sig")
	if err != nil {
		return fmt.Errorf("failed to create temp signature file: %w", err)
	}
	defer func() { _ = os.Remove(tempSig.Name()) }()
	defer func() { _ = tempSig.Close() }()

	if _, err := tempSig.Write(sigData); err != nil {
		return fmt.Errorf("failed to write signature to temp file: %w", err)
	}

	_ = tempSig.Close() // Close before verification

	return v.VerifySignature(filePath, tempSig.Name())
}

// downloadKey downloads a public key from URL
func (v *GPGVerifier) downloadKey(keyURL string) ([]byte, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(keyURL)
	if err != nil {
		return nil, fmt.Errorf("failed to download key: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to download key: HTTP %d", resp.StatusCode)
	}

	return io.ReadAll(resp.Body)
}

// downloadSignature downloads a signature from URL
func (v *GPGVerifier) downloadSignature(sigURL string) ([]byte, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(sigURL)
	if err != nil {
		return nil, fmt.Errorf("failed to download signature: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to download signature: HTTP %d", resp.StatusCode)
	}

	return io.ReadAll(resp.Body)
}

// SystemGPGVerifier uses system GPG for verification (fallback)
type SystemGPGVerifier struct {
	gpgPath string
	tempDir string
}

// NewSystemGPGVerifier creates a GPG verifier using system gpg command
func NewSystemGPGVerifier() (*SystemGPGVerifier, error) {
	gpgPath, err := exec.LookPath("gpg")
	if err != nil {
		gpgPath, err = exec.LookPath("gpgv")
		if err != nil {
			return nil, fmt.Errorf("system gpg not found: %w", err)
		}
	}

	tempDir, err := os.MkdirTemp("", "gpg-verifier-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp dir for gpg: %w", err)
	}

	return &SystemGPGVerifier{
		gpgPath: gpgPath,
		tempDir: tempDir,
	}, nil
}

// Close cleans up temporary keyring resources
func (v *SystemGPGVerifier) Close() error {
	if v.tempDir != "" {
		err := os.RemoveAll(v.tempDir)
		v.tempDir = ""
		return err
	}
	return nil
}

func (v *SystemGPGVerifier) getOrCreateTempDir() (string, error) {
	if v.tempDir == "" {
		tempDir, err := os.MkdirTemp("", "gpg-verifier-*")
		if err != nil {
			return "", fmt.Errorf("failed to create temp dir for gpg: %w", err)
		}
		v.tempDir = tempDir
	}
	return v.tempDir, nil
}

// keyringCommand runs gpg from inside the temporary home and names the home and
// keyring relative to it. The gpg shipped with Git for Windows reads the colon in
// an absolute "C:\..." keyring path as a URL scheme and refuses it. Paths in args
// must be absolute, because the command does not run in the caller's directory.
func (v *SystemGPGVerifier) keyringCommand(ctx context.Context, args ...string) (*exec.Cmd, error) {
	tempDir, err := v.getOrCreateTempDir()
	if err != nil {
		return nil, err
	}

	gpgArgs := append([]string{"--homedir", ".", "--no-default-keyring", "--keyring", "pubring.kbx", "--batch"}, args...)
	cmd := NewCommandContext(ctx, v.gpgPath, gpgArgs...)
	cmd.Dir = tempDir
	cmd.Env = append(os.Environ(), "GNUPGHOME=.")
	return cmd, nil
}

// ImportPublicKeyWithContext imports a public key using system GPG with context
func (v *SystemGPGVerifier) ImportPublicKeyWithContext(ctx context.Context, keyPath string) error {
	absKeyPath, err := filepath.Abs(keyPath)
	if err != nil {
		return fmt.Errorf("failed to resolve public key path: %w", err)
	}
	cmd, err := v.keyringCommand(ctx, "--import", absKeyPath)
	if err != nil {
		return err
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to import public key: %w (output: %s)", err, string(output))
	}
	return nil
}

// VerifyDetachedSignatureWithContext verifies a detached signature using system GPG with context
func (v *SystemGPGVerifier) VerifyDetachedSignatureWithContext(ctx context.Context, filePath, signaturePath string) error {
	absFilePath, err := filepath.Abs(filePath)
	if err != nil {
		return fmt.Errorf("failed to resolve signed file path: %w", err)
	}
	absSignaturePath, err := filepath.Abs(signaturePath)
	if err != nil {
		return fmt.Errorf("failed to resolve signature path: %w", err)
	}
	cmd, err := v.keyringCommand(ctx, "--status-fd", "1", "--verify", absSignaturePath, absFilePath)
	if err != nil {
		return err
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("signature verification failed: %w (output: %s)", err, string(output))
	}

	return nil
}

// Enhanced verifyPluginSignature implementation
func (d *Downloader) verifyPluginSignature(ctx context.Context, pluginPath, downloadURL string) error {
	if d.publicKeyPath == "" {
		if d.logger != nil {
			d.logger.Warning("Plugin signature verification failed: no public key configured")
		}
		return ErrNoPublicKey
	}

	// Generate signature URL (assuming .sig suffix)
	signatureURL := downloadURL + ".sig"

	// Try modern Go crypto first
	verifier := NewGPGVerifier()

	// Load public key
	if err := verifier.LoadPublicKey(d.publicKeyPath); err != nil {
		if d.logger != nil {
			d.logger.Warning("Failed to load public key with Go crypto: %v", err)
		}

		// Fallback to system GPG
		return d.verifyWithSystemGPG(ctx, pluginPath, signatureURL)
	}

	// Verify using Go crypto
	if err := verifier.VerifySignatureFromURL(pluginPath, signatureURL); err != nil {
		if d.logger != nil {
			d.logger.Warning("Go crypto verification failed: %v", err)
		}

		// Fallback to system GPG
		return d.verifyWithSystemGPG(ctx, pluginPath, signatureURL)
	}

	if d.logger != nil {
		d.logger.Success("Plugin signature verification successful")
	}
	return nil
}

// verifyWithSystemGPG falls back to system GPG for verification
func (d *Downloader) verifyWithSystemGPG(ctx context.Context, pluginPath, signatureURL string) error {
	verifier, err := NewSystemGPGVerifier()
	if err != nil {
		return fmt.Errorf("system GPG not available: %w", err)
	}
	defer func() { _ = verifier.Close() }()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// Import public key if it's a file path
	if !strings.HasPrefix(d.publicKeyPath, "http") && FileExists(d.publicKeyPath) {
		if err := verifier.ImportPublicKeyWithContext(ctx, d.publicKeyPath); err != nil {
			return fmt.Errorf("failed to import public key: %w", err)
		}
	} else if strings.HasPrefix(d.publicKeyPath, "http://") || strings.HasPrefix(d.publicKeyPath, "https://") {
		// Download key to temp file and import
		keyData, err := d.downloadKeyData(ctx, d.publicKeyPath)
		if err != nil {
			return fmt.Errorf("failed to download public key: %w", err)
		}
		tempKey, err := os.CreateTemp("", "plugin-key-*.asc")
		if err != nil {
			return fmt.Errorf("failed to create temp key file: %w", err)
		}
		defer func() { _ = os.Remove(tempKey.Name()) }()
		if _, err := tempKey.Write(keyData); err != nil {
			_ = tempKey.Close()
			return fmt.Errorf("failed to write temp key file: %w", err)
		}
		_ = tempKey.Close()

		if err := verifier.ImportPublicKeyWithContext(ctx, tempKey.Name()); err != nil {
			return fmt.Errorf("failed to import public key: %w", err)
		}
	}

	// Download signature
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, signatureURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create signature request: %w", err)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to download signature: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("signature not available: HTTP %d", resp.StatusCode)
	}

	// Create temporary signature file
	tempSig, err := os.CreateTemp("", "plugin-sig-*.sig")
	if err != nil {
		return fmt.Errorf("failed to create temp signature file: %w", err)
	}
	defer func() { _ = os.Remove(tempSig.Name()) }()
	defer func() { _ = tempSig.Close() }()

	if _, err := io.Copy(tempSig, resp.Body); err != nil {
		return fmt.Errorf("failed to save signature: %w", err)
	}

	_ = tempSig.Close() // Close before verification

	// Verify signature
	if err := verifier.VerifyDetachedSignatureWithContext(ctx, pluginPath, tempSig.Name()); err != nil {
		return fmt.Errorf("signature verification failed: %w", err)
	}

	if d.logger != nil {
		d.logger.Success("Plugin signature verification successful (system GPG)")
	}
	return nil
}

func (d *Downloader) downloadKeyData(ctx context.Context, keyURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, keyURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create key download request: %w", err)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to download key: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to download key: HTTP %d", resp.StatusCode)
	}

	return io.ReadAll(resp.Body)
}
