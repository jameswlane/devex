package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// OpenPGP packet tags that carry secret key material (RFC 9580, section 5).
const (
	secretKeyTag    = 5
	secretSubkeyTag = 7
)

var (
	errPrivateKey = errors.New("it holds a private key; remove it, and export the public key instead with 'gpg --armor --export <fingerprint>'")

	// privateKeyHeader matches the start of a PGP, PEM or OpenSSH private key,
	// also after YAML folded its lines into one.
	privateKeyHeader = regexp.MustCompile(`(?i)-----BEGIN[ A-Z0-9]*(PRIVATE|SECRET) KEY`)
)

// loadKey checks that src names exactly one key, and reads a key that comes
// with the configuration. It writes nothing, so a wrong key stops the command
// before its first change.
func (a *APTInstaller) loadKey(src APTSource) (APTSource, error) {
	src.localKey = nil
	given := make([]string, 0, 3)
	for _, field := range []struct{ name, value string }{
		{"key_url", src.KeyURL}, {"key_data", src.KeyData}, {"key_file", src.KeyFile},
	} {
		if strings.TrimSpace(field.value) != "" {
			given = append(given, field.name)
		}
	}
	if len(given) > 1 {
		return src, fmt.Errorf("source %q: set only one of key_url, key_data and key_file, not %s", src.Name, strings.Join(given, " and "))
	}
	if len(given) == 0 {
		return src, fmt.Errorf("source %q: key URL cannot be empty: set one of key_url, key_data and key_file", src.Name)
	}
	if given[0] == "key_url" {
		if err := a.validateKeyURL(src.KeyURL); err != nil {
			return src, fmt.Errorf("source %q: %w", src.Name, err)
		}
		return src, nil
	}
	if err := validateFingerprint(src.KeyFingerprint); err != nil {
		return src, fmt.Errorf("source %q: %w", src.Name, err)
	}

	label, data := "key_data", []byte(src.KeyData)
	if given[0] == "key_file" {
		if holdsKeyText(src.KeyFile) {
			// The value isn't shown, because it can be a private key.
			return src, fmt.Errorf("source %q: key_file must be the path of a file; put the key itself in key_data", src.Name)
		}
		label = fmt.Sprintf("key_file %q", src.KeyFile)
		var err error
		if data, err = readKeyFile(src.KeyFileRoot, src.KeyFile); err != nil {
			return src, fmt.Errorf("source %q: %s: %w", src.Name, label, err)
		}
	}
	key, err := localAPTKey(data, src.KeyFingerprint, given[0] == "key_data")
	if err != nil {
		return src, fmt.Errorf("source %q: %s: %w", src.Name, label, err)
	}
	src.localKey = key
	return src, nil
}

func holdsKeyText(value string) bool {
	return strings.ContainsAny(value, "\r\n") || strings.Contains(value, "-----") || strings.Contains(strings.ToUpper(value), " KEY BLOCK")
}

// readKeyFile reads name below root, the folder of the configuration that
// names it. os.Root refuses every path and link that leads outside.
func readKeyFile(root, name string) ([]byte, error) {
	if !filepath.IsLocal(name) {
		return nil, errors.New("the path must be relative to the configuration folder and stay inside it")
	}
	if !filepath.IsAbs(root) {
		return nil, errors.New("the configuration folder it belongs to is not known; update DevEx, or put the key in key_data")
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open the configuration folder: %w", err)
	}
	defer func() { _ = dir.Close() }()
	// O_NONBLOCK, because opening a pipe would wait for a writer.
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("read it in the configuration folder %s: %w", root, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read it in the configuration folder %s: %w", root, err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxAptKeySize+1))
	if err != nil {
		return nil, fmt.Errorf("read it in the configuration folder %s: %w", root, err)
	}
	return data, nil
}

// localAPTKey returns the pinned key of data in binary form. Its errors never
// repeat data, which can hold a private key.
func localAPTKey(data []byte, fingerprint string, armoredOnly bool) ([]byte, error) {
	switch {
	case len(bytes.TrimSpace(data)) == 0:
		return nil, errors.New("it is empty")
	case len(data) > maxAptKeySize:
		return nil, fmt.Errorf("it is larger than %d bytes", maxAptKeySize)
	case privateKeyHeader.Match(data):
		return nil, errPrivateKey
	}
	keyring := data
	if armored := bytes.Contains(data, []byte(armorBeginPublicKey)); armored {
		decoded, err := dearmorBlocks(data)
		if err != nil {
			return nil, fmt.Errorf("it is not a readable public key: %w", err)
		}
		keyring = decoded
	} else if armoredOnly {
		return nil, fmt.Errorf("it must be an armored public key that starts with %q", armorBeginPublicKey)
	}
	packets, readErr := keyPackets(keyring)
	for _, p := range packets {
		if p.Tag == secretKeyTag || p.Tag == secretSubkeyTag {
			return nil, errPrivateKey
		}
	}
	if readErr != nil {
		return nil, errors.New("it is not a readable public key")
	}
	entities, err := openpgp.ReadKeyRing(bytes.NewReader(keyring))
	if err != nil {
		return nil, errors.New("it is not a readable public key")
	}
	key, found, err := selectAPTKey(entities, fingerprint)
	if err != nil {
		return nil, err
	}
	if key == nil {
		return nil, fmt.Errorf("GPG key fingerprint mismatch: key_fingerprint is %s, the key has %s", normalizeFingerprint(fingerprint), strings.Join(found, ", "))
	}
	return key, nil
}

// keyPackets returns the packets before the first unreadable one too.
func keyPackets(keyring []byte) ([]*packet.OpaquePacket, error) {
	var packets []*packet.OpaquePacket
	reader := packet.NewOpaqueReader(bytes.NewReader(keyring))
	for {
		p, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return packets, nil
		}
		if p != nil {
			packets = append(packets, p)
		}
		if err != nil {
			return packets, err
		}
	}
}

// claimKey refuses a second key for a source in one request. Apps that share a
// source would otherwise overwrite each other's key on every run.
func (s *ownershipState) claimKey(src APTSource) error {
	if src.localKey == nil {
		return nil
	}
	claimed, found := s.localKeys[src.Name]
	if found && !sameAPTKey(claimed, src.localKey) {
		return fmt.Errorf("source %q: another app or the settings give it a different key; use the same key for both", src.Name)
	}
	if s.localKeys == nil {
		s.localKeys = map[string][]byte{}
	}
	s.localKeys[src.Name] = src.localKey
	return nil
}

// sameAPTKey compares two keyrings without the order of their packets: a key
// with several user IDs is serialized in a different order on every run.
func sameAPTKey(a, b []byte) bool {
	first, errA := keyPackets(a)
	second, errB := keyPackets(b)
	if errA != nil || errB != nil {
		return bytes.Equal(a, b)
	}
	return slices.Equal(packetSet(first), packetSet(second))
}

func packetSet(packets []*packet.OpaquePacket) []string {
	set := make([]string, 0, len(packets))
	for _, p := range packets {
		set = append(set, string(append([]byte{p.Tag}, p.Contents...)))
	}
	slices.Sort(set)
	return set
}
