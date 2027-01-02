package rpm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const signatureCheck = "a trusted RPM signature"

// Files holds one transaction's private copies. Repository names pass through
// unchanged. Call Close even if preparing the transaction fails.
type Files map[string]*packageFile

type packageFile struct {
	verification sdk.ArtifactVerification
	remote       bool
	dir, path    string
	result       sdk.VerificationResult
}

// Add binds verification to one item before deduplication by DNF or YUM.
func (files Files) Add(packages []string, metadata sdk.ArtifactVerification, options map[string]any) error {
	verification, err := sdk.VerificationFromOptions(metadata, options)
	if err != nil {
		return err
	}
	if verification != (sdk.ArtifactVerification{}) && (len(packages) != 1 || !IsFile(packages[0])) {
		return errors.New("verification requires exactly one RPM file or URL per item")
	}
	for _, source := range packages {
		if strings.HasPrefix(source, "-") || strings.TrimSpace(source) == "" {
			return fmt.Errorf("invalid package name: %q", source)
		}
		if !IsFile(source) {
			continue
		}
		if previous := files[source]; previous != nil && previous.verification != verification {
			return errors.New("conflicting verification for the same RPM file")
		}
		remote := strings.Contains(source, "://")
		if remote {
			u, err := url.Parse(source)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" {
				return errors.New("RPM downloads require an HTTPS URL")
			}
		} else if err := ValidateLocal(source); err != nil {
			return err
		}
		files[source] = &packageFile{verification: verification, remote: remote}
	}
	return nil
}

// ValidateLocal checks a file before copying it or querying its package name.
func ValidateLocal(source string) error {
	if strings.Contains(source, "://") {
		return errors.New("cannot query a remote RPM file")
	}
	if !strings.HasSuffix(strings.ToLower(source), ".rpm") {
		return fmt.Errorf("%q is not an .rpm file; use dnf or zypper to install by name", source)
	}
	info, err := os.Stat(source)
	if os.IsNotExist(err) {
		return fmt.Errorf("RPM package file %q does not exist", source)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("RPM package file %q is not a regular file", source)
	}
	return nil
}

// Prepare verifies the entire batch before the first privileged operation.
func (files Files) Prepare(ctx context.Context, options sdk.ArtifactFetchOptions) error {
	for source, file := range files {
		if err := file.prepare(ctx, source, options); err != nil {
			if file.remote {
				source = sdk.ShownURL(source)
			}
			return fmt.Errorf("verify RPM %s: %w", source, err)
		}
	}
	return nil
}

func (f *packageFile) prepare(ctx context.Context, source string, options sdk.ArtifactFetchOptions) error {
	dir, err := os.MkdirTemp("", "devex-rpm-")
	if err != nil {
		return err
	}
	f.dir = dir
	name := "package.rpm"
	if !f.remote && f.verification.ChecksumURL != "" {
		name = filepath.Base(source)
	}
	f.path = filepath.Join(dir, name)
	if err := os.WriteFile(f.path, nil, 0o600); err != nil {
		return err
	}
	if f.remote {
		f.result, err = sdk.FetchCheckedArtifact(ctx, source, f.path, f.verification, options, download, func(sdk.VerificationResult) error { return checkSignature(ctx, dir, name) })
		return err
	}
	if options.Offline && (f.verification.SignatureURL != "" || f.verification.ChecksumURL != "") {
		return errors.New("cannot fetch RPM verification files offline")
	}
	if err := sdk.CopyCachedArtifact(ctx, source, f.path); err != nil {
		return err
	}
	f.result, err = sdk.VerifyArtifact(ctx, f.path, f.verification)
	if err != nil {
		return err
	}
	return checkSignature(ctx, dir, name)
}

func checkSignature(ctx context.Context, dir, name string) error {
	// rpmkeys accepts manifests as well as packages. Never give it a list of
	// other files or URLs to verify in place of this artifact.
	file, err := os.OpenInRoot(dir, name)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	var magic [4]byte
	if _, err := io.ReadFull(file, magic[:]); err != nil || string(magic[:]) != "\xed\xab\xee\xdb" {
		return errors.New("invalid RPM file header")
	}
	output, _, err := sdk.RunQuery(ctx, "rpmkeys", "--checksig", file.Name())
	if err != nil {
		return fmt.Errorf("RPM signature or digest check failed: %w", err)
	}
	// An unsigned package can exit successfully with just "digests OK".
	if !strings.HasSuffix(strings.TrimSpace(output), " signatures OK") {
		return errors.New("missing a trusted RPM signature")
	}
	return nil
}

func download(ctx context.Context, source, destination string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return errors.New("invalid RPM download URL")
	}
	client := http.Client{Transport: sdk.ArtifactTransport{}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != "https" || req.URL.Hostname() == "" {
			return errors.New("unsafe or excessive RPM redirects")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			return e.Err
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	root, err := os.OpenRoot(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenFile(filepath.Base(destination), os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, resp.Body)
	return errors.Join(err, file.Close())
}

// Paths substitutes only verified files for their original operands.
func (files Files) Paths(packages []string) []string {
	paths := make([]string, len(packages))
	for i, pkg := range packages {
		paths[i] = pkg
		if file := files[pkg]; file != nil {
			paths[i] = file.path
		}
	}
	return paths
}

func (files Files) Close() {
	for _, f := range files {
		if f.dir != "" {
			_ = os.RemoveAll(f.dir)
		}
	}
}

// Describe includes the signature requirement even for a local file.
func (files Files) Describe(desc *sdk.Description) {
	for i, action := range desc.Actions {
		if f := files[action.Target]; f != nil {
			if f.remote {
				desc.Downloads = append(desc.Downloads, sdk.PlannedDownload{URL: action.Target, Verification: f.verification, Detail: "must have " + signatureCheck})
				desc.Actions[i].Target = sdk.ShownURL(action.Target)
			}
			desc.Actions[i].Detail = "verify " + f.verification.Checks(signatureCheck) + " for " + desc.Actions[i].Target
		}
	}
}

// Changes reports the checks in a dry run and the verified checksum on success.
func (files Files) Changes(packages []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(packages))
	for _, pkg := range packages {
		change := sdk.Change{Kind: "package", Action: action, Name: pkg}
		if f := files[pkg]; f != nil {
			if f.remote {
				change.Name = sdk.ShownURL(pkg)
			}
			change.Detail = f.result.Detail()
			if f.path == "" {
				change.Detail = map[string]any{"verification": f.verification.Checks(signatureCheck)}
			}
		}
		changes = append(changes, change)
	}
	return changes
}
