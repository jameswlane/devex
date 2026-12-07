package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
)

const (
	// GPGKeyDownloadTimeout defines the timeout for GPG key download operations.
	GPGKeyDownloadTimeout = 60 * time.Second

	// maxAptKeySize bounds a downloaded APT key; real keyrings are a few KiB.
	maxAptKeySize = 1 << 20

	armorBeginPublicKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----"
	armorEndPublicKey   = "-----END PGP PUBLIC KEY BLOCK-----"
)

// NormalizeFingerprint drops spaces and "0x" so pins compare in one uppercase form.
func NormalizeFingerprint(fingerprint string) string {
	return normalizeFingerprint(fingerprint)
}

func normalizeFingerprint(fingerprint string) string {
	fp := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(fingerprint), " ", ""))
	return strings.TrimPrefix(fp, "0X")
}

// PinnedAPTKey parses an armored or binary keyring and returns only the key
// whose primary fingerprint matches the pin, in binary form, so the keyring
// that APT trusts contains nothing else from the download.
func PinnedAPTKey(data []byte, fingerprint string) ([]byte, error) {
	return pinnedAptKey(data, fingerprint)
}

func pinnedAptKey(data []byte, fingerprint string) ([]byte, error) {
	want := normalizeFingerprint(fingerprint)
	var entities openpgp.EntityList
	var err error
	if bytes.Contains(data, []byte(armorBeginPublicKey)) {
		var keyring []byte
		keyring, err = DearmorPublicKey(data)
		if err == nil {
			entities, err = openpgp.ReadKeyRing(bytes.NewReader(keyring))
		}
	} else {
		entities, err = openpgp.ReadKeyRing(bytes.NewReader(data))
	}
	if err != nil {
		return nil, fmt.Errorf("cannot parse the downloaded GPG key: %w", err)
	}
	found := make([]string, 0, len(entities))
	for _, entity := range entities {
		got := fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint)
		if got == want {
			var out bytes.Buffer
			if err := entity.Serialize(&out); err != nil {
				return nil, fmt.Errorf("cannot write the pinned GPG key %s: %w", want, err)
			}
			return out.Bytes(), nil
		}
		found = append(found, got)
	}
	return nil, fmt.Errorf("GPG key fingerprint mismatch: expected %s, the download has %s; the catalog's key_fingerprint is out of date or the key was tampered with",
		want, strings.Join(found, ", "))
}

// downloadAptKey fetches an APT key over HTTPS with a size limit.
func (a *APTInstaller) downloadAptKey(ctx context.Context, keyURL string) ([]byte, error) {
	if err := a.validateKeyURL(keyURL); err != nil {
		return nil, err
	}
	downloadCtx, cancel := context.WithTimeout(ctx, GPGKeyDownloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(downloadCtx, http.MethodGet, keyURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create GPG key request %s: %w", keyURL, err)
	}
	client := a.httpClient
	if client == nil {
		client = &http.Client{Timeout: GPGKeyDownloadTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download GPG key %s: %w", keyURL, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			a.getLogger().Warning("Failed to close response body: %v", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download GPG key %s: HTTP %d", keyURL, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAptKeySize+1))
	if err != nil {
		return nil, fmt.Errorf("download GPG key %s: %w", keyURL, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("received empty response for GPG key from %q", keyURL)
	}
	if len(data) > maxAptKeySize {
		return nil, fmt.Errorf("download GPG key %s: larger than %d bytes", keyURL, maxAptKeySize)
	}
	return data, nil
}

// keyringMatchesFingerprint reports whether keyPath is a binary keyring
// containing exactly the single primary key matching fingerprint.
func keyringMatchesFingerprint(keyPath, fingerprint string) bool {
	data, err := os.ReadFile(keyPath)
	if err != nil || len(data) == 0 {
		return false
	}
	entities, err := openpgp.ReadKeyRing(bytes.NewReader(data))
	if err != nil || len(entities) != 1 {
		return false
	}
	return fmt.Sprintf("%X", entities[0].PrimaryKey.Fingerprint) == normalizeFingerprint(fingerprint)
}

// DearmorPublicKey converts ASCII-armored public keys into the binary keyring
// format that `gpg --dearmor` produces and APT's signed-by option reads. Like
// gpg, it decodes every armored block, so vendors that ship rollover keys in
// separate blocks keep all of them.
func DearmorPublicKey(armored []byte) ([]byte, error) {
	var keyring []byte
	var block []string
	inBlock := false
	for _, line := range strings.Split(string(armored), "\n") {
		marker := strings.TrimRight(line, " \t\r")
		switch {
		case marker == armorBeginPublicKey:
			if inBlock {
				return nil, fmt.Errorf("armored key block is missing its END line")
			}
			inBlock = true
			block = []string{marker}
		case marker == armorEndPublicKey && inBlock:
			inBlock = false
			block = append(block, marker)
			decoded, err := armor.Decode(strings.NewReader(strings.Join(block, "\n") + "\n"))
			if err != nil {
				return nil, err
			}
			if decoded.Type != openpgp.PublicKeyType {
				return nil, fmt.Errorf("unexpected armor type %q", decoded.Type)
			}
			body, err := io.ReadAll(decoded.Body)
			if err != nil {
				return nil, err
			}
			if len(body) == 0 {
				return nil, fmt.Errorf("armored key block is empty")
			}
			keyring = append(keyring, body...)
		case inBlock:
			block = append(block, line)
		}
	}
	if inBlock {
		return nil, fmt.Errorf("armored key block is missing its END line")
	}
	if len(keyring) == 0 {
		return nil, fmt.Errorf("no public key block found")
	}
	entities, err := openpgp.ReadKeyRing(bytes.NewReader(keyring))
	if err != nil {
		return nil, err
	}
	if len(entities) == 0 {
		return nil, fmt.Errorf("no public keys found")
	}
	return keyring, nil
}
