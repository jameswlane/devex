package tryrun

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

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
)

var credential = regexp.MustCompile(`(?i)(^|/)(\.ssh|\.gnupg|\.aws|\.azure|\.kube|\.docker|\.password-store|(\.config/)?(gcloud|gh|glab-cli|glab|doctl|op|rclone|containers|keyring|helm)|\.config/git/credentials|\.config/aws|\.config/azure|\.s3cfg|\.boto|\.vault-token|\.gem/credentials|\.kubeconfig|\.pulumi/credentials\.json|\.local/share/keyrings|\.terraform\.d|\.cargo/credentials(\.toml)?|\.netrc|_netrc|\.npmrc|\.pypirc|\.git-credentials|\.authinfo|\.env(\..*)?|id_(rsa|dsa|ed25519|ecdsa).*|credentials(\.json)?|kubeconfig|.*\.(pem|key|p12|pfx|kdbx|gpg|jks))(/|$)`)
var privateKey = regexp.MustCompile(`(?i)-----BEGIN [^-\r\n]*PRIVATE KEY`)
var credentialsURL = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^/\s"'<>?#]*@`)

type inputs struct {
	roots   []string
	allowed map[string][]byte
	copied  map[string]string
	files   []trybox.File
	labels  []string
}

func newInputs(settings config.CrossPlatformSettings, allow []string) (*inputs, error) {
	in := &inputs{allowed: map[string][]byte{}, copied: map[string]string{}}
	d, t, u := settings.GetAllConfigDirs()
	for _, dir := range []string{d, t, u} {
		if root, err := canonical(dir); err == nil {
			in.roots = append(in.roots, root)
		}
	}
	for _, raw := range allow {
		name, err := sourcePath(raw)
		if err == nil {
			in.allowed[name], err = readInput(name)
		}
		if err != nil {
			return nil, fmt.Errorf("--allow-file %q: %w", raw, err)
		}
	}
	return in, nil
}

func canonical(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func sourcePath(raw string) (string, error) {
	expanded, err := configfiles.Expand(raw)
	if err != nil {
		return "", err
	}
	path, err := canonical(expanded)
	if err != nil {
		return "", err
	}
	if credential.MatchString(filepath.ToSlash(expanded)) || credential.MatchString(filepath.ToSlash(path)) {
		return "", errors.New("keys and credential files can't be copied")
	}
	return path, nil
}

func readInput(path string) ([]byte, error) {
	return readInside(filepath.Dir(path), filepath.Base(path))
}

// readInside can't leave dir, even when a folder in name becomes a link after
// the check. It returns the checked bytes, so a later replacement can't change
// what goes in.
func readInside(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("choose one regular file, not a folder or device")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("file changed during the check")
	}
	const limit = 32 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("file is larger than 32 MiB")
	}
	if privateKey.Match(data) || credentialsURL.Match(data) || bytes.Contains(data, []byte("PuTTY-User-Key-File-")) {
		return nil, errors.New("file contains a key or credentials")
	}
	return data, nil
}

func (in *inputs) copy(raw string) (string, string) {
	source, err := sourcePath(raw)
	if err != nil {
		return "", err.Error()
	}
	if dest := in.copied[source]; dest != "" {
		return dest, ""
	}
	data, ok := in.allowed[source]
	if !ok {
		i := slices.IndexFunc(in.roots, func(dir string) bool {
			rel, err := filepath.Rel(dir, source)
			return err == nil && filepath.IsLocal(rel)
		})
		if i < 0 {
			return "", source + " is outside the configuration folders. Use --allow-file to include it"
		}
		rel, err := filepath.Rel(in.roots[i], source)
		if err == nil {
			data, err = readInside(in.roots[i], rel)
		}
		if err != nil {
			return "", err.Error()
		}
	}
	dest := fmt.Sprintf("%s/files/%d", trybox.Dir, len(in.files))
	in.copied[source] = dest
	in.addFile(source, trybox.File{Path: dest, Mode: 0444, Data: data})
	return dest, ""
}

func (in *inputs) addFile(label string, f trybox.File) {
	in.files = append(in.files, f)
	in.labels = append(in.labels, strings.ReplaceAll(label, "\n", " ")+" -> "+f.Path)
}
