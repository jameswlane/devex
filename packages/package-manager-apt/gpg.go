package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	// GPGKeyDownloadTimeout defines the timeout for GPG key download operations.
	GPGKeyDownloadTimeout = 60 * time.Second

	// maxAptKeySize bounds a downloaded APT key; real keyrings are a few KiB.
	maxAptKeySize = 1 << 20

	armorBeginPublicKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----"
	armorEndPublicKey   = "-----END PGP PUBLIC KEY BLOCK-----"
)

// normalizeFingerprint drops spaces and "0x" so pins compare in one uppercase form.
func normalizeFingerprint(fingerprint string) string {
	fp := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(fingerprint), " ", ""))
	return strings.TrimPrefix(fp, "0X")
}

// pinnedAptKey parses an armored or binary keyring and returns only the key
// whose primary fingerprint matches the pin, in binary form, so the keyring
// that APT trusts contains nothing else from the download.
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
	key, found, err := selectAPTKey(entities, fingerprint)
	if err != nil {
		return nil, err
	}
	if key == nil {
		return nil, fmt.Errorf("GPG key fingerprint mismatch: expected %s, the download has %s; the catalog's key_fingerprint is out of date or the key was tampered with",
			want, strings.Join(found, ", "))
	}
	return key, nil
}

// selectAPTKey returns the key whose primary fingerprint matches the pin in
// binary form, or nil and the fingerprints there are.
func selectAPTKey(entities openpgp.EntityList, fingerprint string) (key []byte, found []string, err error) {
	want := normalizeFingerprint(fingerprint)
	for _, entity := range entities {
		got := fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint)
		if got == want {
			var out bytes.Buffer
			if err := entity.Serialize(&out); err != nil {
				return nil, nil, fmt.Errorf("cannot write the pinned GPG key %s: %w", want, err)
			}
			return out.Bytes(), nil, nil
		}
		found = append(found, got)
	}
	return nil, found, nil
}

// errNoCARoots names the missing prerequisite when Go's TLS client has no
// CA roots to verify a key_url's certificate against (#1018).
var errNoCARoots = errors.New("no trusted CA certificates on this host; install them with 'sudo apt-get install ca-certificates' and retry")

// systemCertPool is x509.SystemCertPool, replaceable in tests.
var systemCertPool = x509.SystemCertPool

// checkCARoots stops before any APT source change when a source's keyring must
// be downloaded and the host has no CA roots, since that key_url download would
// then fail its TLS handshake.
func (a *APTInstaller) checkCARoots(st *ownershipState, offline bool, groups ...[]APTSource) error {
	if a.httpClient != nil {
		// An injected client brings its own trust configuration.
		return nil
	}
	needsDownload := false
	for _, sources := range groups {
		for _, src := range sources {
			if offline && keyringMatchesFingerprint(a.keyringFilePath(src.Name), src.KeyFingerprint) {
				continue
			}
			if a.needsKeyDownload(src, st) {
				needsDownload = true
			}
		}
	}
	if !needsDownload {
		return nil
	}
	pool, err := systemCertPool()
	if err != nil {
		return fmt.Errorf("cannot download APT repository keys: %w (%v)", errNoCARoots, err) //nolint:errorlint // errNoCARoots is wrapped; the second error is only shown
	}
	// With the CA bundle missing, Go's Linux loader returns an empty pool and
	// no error. Platform verifier pools (macOS, Windows) never equal a new pool.
	if pool == nil || pool.Equal(x509.NewCertPool()) {
		return fmt.Errorf("cannot download APT repository keys: %w", errNoCARoots)
	}
	return nil
}

// needsKeyDownload mirrors applySource's skips: a source already configured
// outside DevEx (#705) or whose keyring matches its pin and is current needs no download.
func (a *APTInstaller) needsKeyDownload(src APTSource, st *ownershipState) bool {
	if src.localKey != nil {
		return false
	}
	if _, found := a.findPreExistingSourceForURI(src.URI, st); found {
		return false
	}
	sourcePath := a.sourceFilePath(src.Name)
	if _, err := os.Lstat(sourcePath); err == nil && !st.isOwned(sourcePath) {
		return false
	}
	keyPath := a.keyringFilePath(src.Name)
	if _, err := os.Lstat(keyPath); err == nil && !st.isOwned(keyPath) {
		// applySource keeps an unowned keyring and only checks its pin.
		return false
	}
	if !keyringMatchesFingerprint(keyPath, src.KeyFingerprint) {
		return true
	}
	data, err := os.ReadFile(keyPath)
	return err == nil && st.isOwned(keyPath) && st.entryFor(keyPath).SHA256 == sha256Hex(data) && aptKeyExpired(data, a.now())
}

// aptKeyExpired considers all self-certifications. A vendor may extend a
// key on another identity, or rotate just the signing subkey.
func aptKeyExpired(data []byte, now time.Time) bool {
	entities, err := openpgp.ReadKeyRing(bytes.NewReader(data))
	if err != nil || len(entities) != 1 {
		return false
	}
	e := entities[0]
	primary, _ := e.PrimarySelfSignature()
	if primary == nil || e.PrimaryKey.CreationTime.After(now) {
		return false
	}
	expired := e.PrimaryKey.KeyExpired(primary, now) || primary.SigExpired(now)
	if e.PrimaryKey.Version != 6 && expired {
		for _, id := range e.Identities {
			if sig := id.SelfSignature; sig != nil && len(id.Revocations) == 0 && !e.PrimaryKey.KeyExpired(sig, now) && !sig.SigExpired(now) {
				expired = false
				break
			}
		}
	}
	if expired {
		return true
	}
	hasSigner := false
	for _, sub := range e.Subkeys {
		if sub.Revoked(now) || !sub.Sig.FlagsValid || !sub.Sig.FlagSign || !sub.PublicKey.PubKeyAlgo.CanSign() {
			continue
		}
		hasSigner = true
		if !sub.PublicKey.KeyExpired(sub.Sig, now) && !sub.Sig.SigExpired(now) {
			return false
		}
	}
	return hasSigner
}

// refreshKeyring replaces an expired key from key_url, and a key from key_data
// or key_file that changed. It only touches an unmodified keyring that DevEx
// wrote, runs under the ownership lock and never claims a new file. A key with
// another fingerprint also needs owner to be the only one that uses the keyring.
func (a *APTInstaller) refreshKeyring(ctx context.Context, owner string, src APTSource, st *ownershipState, offline bool) (*sdk.Change, error) {
	if err := validateSourceName(src.Name); err != nil {
		return nil, err
	}
	path := a.keyringFilePath(src.Name)
	if !st.isOwned(path) || (src.localKey == nil && offline) {
		return nil, nil
	}
	entry := st.entryFor(path)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read apt-keyring %s: %w", path, err)
	}
	if sha256Hex(data) != entry.SHA256 {
		return nil, nil
	}
	if !keyringMatchesFingerprint(path, src.KeyFingerprint) {
		if src.localKey == nil {
			return nil, nil
		}
		if isOwner, others, _ := st.hasOwner(path, owner); !isOwner || others > 0 {
			a.getLogger().Warning("Keeping %s: another app uses it with a key that has a different fingerprint", path)
			return nil, nil
		}
	}
	if src.localKey != nil {
		if aptKeyExpired(src.localKey, a.now()) {
			a.getLogger().Warning("The configured APT key for %s has expired; keeping %s", src.Name, path)
			return nil, nil
		}
		if sameAPTKey(data, src.localKey) {
			return nil, nil
		}
	} else if !aptKeyExpired(data, a.now()) {
		return nil, nil
	}
	change := &sdk.Change{Kind: "apt-keyring", Action: "updated", Name: path}
	if st.plan != nil {
		return change, nil
	}
	pinned, err := a.sourceKey(ctx, src, st)
	if err != nil {
		return nil, err
	}
	if aptKeyExpired(pinned, a.now()) {
		a.getLogger().Warning("Downloaded APT key for %s is still expired; keeping %s", src.Name, path)
		return nil, nil
	}
	// A user may have edited or removed the file while the download ran.
	current, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("recheck apt-keyring %s: %w", path, err)
	}
	if !bytes.Equal(current, data) {
		return nil, nil
	}
	if err := a.installSystemFile(ctx, st, path, pinned); err != nil {
		return nil, err
	}
	entry.SHA256 = sha256Hex(pinned)
	entry.Fingerprint = normalizeFingerprint(src.KeyFingerprint)
	if source := st.entryFor(a.sourceFilePath(src.Name)); source != nil && source.Fingerprint != "" {
		source.Fingerprint = entry.Fingerprint
	}
	return change, nil
}

// sourceKey returns the pinned key of src. A dry run downloads nothing, so it
// gets no key for a key_url.
func (a *APTInstaller) sourceKey(ctx context.Context, src APTSource, st *ownershipState) ([]byte, error) {
	if src.localKey != nil || st.plan != nil {
		return src.localKey, nil
	}
	raw, err := a.downloadAptKey(ctx, src.KeyURL)
	if err != nil {
		return nil, err
	}
	pinned, err := pinnedAptKey(raw, src.KeyFingerprint)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src.KeyURL, err)
	}
	return pinned, nil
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
		var systemRoots x509.SystemRootsError
		if errors.As(err, &systemRoots) {
			return nil, fmt.Errorf("download GPG key %s: %w (%v)", keyURL, errNoCARoots, err) //nolint:errorlint // errNoCARoots is wrapped; the second error is only shown
		}
		var unknownAuthority x509.UnknownAuthorityError
		if errors.As(err, &unknownAuthority) {
			return nil, fmt.Errorf("download GPG key %s: %w; the server's certificate is not trusted by this host, and if 'ca-certificates' is missing, install it with 'sudo apt-get install ca-certificates' and retry", keyURL, err)
		}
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
	keyring, err := dearmorBlocks(armored)
	if err != nil {
		return nil, err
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

// dearmorBlocks returns the joined contents of every public key block.
func dearmorBlocks(armored []byte) ([]byte, error) {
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
	return keyring, nil
}
