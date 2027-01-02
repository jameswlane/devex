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
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const stagedName = "package.rpm"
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
			return fmt.Errorf("invalid package name: %q", sdk.ShownOperand(source))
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
		return fmt.Errorf("RPM package %q: %w", source, os.ErrNotExist)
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
	tmp, err := filepath.Abs(os.TempDir())
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(tmp, "devex-rpm-")
	if err != nil {
		return err
	}
	f.dir = dir
	name := stagedName
	if !f.remote && f.verification.ChecksumURL != "" {
		name = filepath.Base(source)
	}
	f.path = filepath.Join(dir, name)
	if err := os.WriteFile(f.path, nil, 0o600); err != nil {
		return err
	}
	if f.remote {
		f.result, err = sdk.FetchCheckedArtifact(ctx, source, f.path, f.verification, options, download, func(sdk.VerificationResult) error { return checkSignature(ctx, dir) })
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
	// The checksum list uses the original basename. Give rpmkeys only a
	// fixed operand so that the filename cannot become a diagnostic line.
	if name != stagedName {
		path := filepath.Join(dir, stagedName)
		if err := os.Rename(f.path, path); err != nil {
			return err
		}
		f.path = path
	}
	return checkSignature(ctx, dir)
}

func checkSignature(ctx context.Context, dir string) error {
	// rpmkeys accepts manifests as well as packages. Never give it a list of
	// other files or URLs to verify in place of this artifact.
	file, err := os.OpenInRoot(dir, stagedName)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	var magic [4]byte
	if _, err := io.ReadFull(file, magic[:]); err != nil || string(magic[:]) != "\xed\xab\xee\xdb" {
		return errors.New("invalid RPM file header")
	}
	// Keep the platform's own configuration and keyring. In particular, a
	// caller's ~/.rpmmacros, XDG configuration or RPM_* settings can change
	// the database used to decide whether a signer is trusted.
	const operand = "./" + stagedName
	cmd := sdk.NewCommandContext(ctx, "rpmkeys", "--checksig", "-v", operand)
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C", "HOME=/dev/null", "XDG_CONFIG_HOME=/dev/null"}
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	diagnostics, ok := strings.CutPrefix(string(output), operand+":\n")
	if !ok {
		if err != nil {
			return fmt.Errorf("RPM signature check failed: %w", err)
		}
		return errors.New("unexpected rpmkeys output, do not install this file")
	}
	return signatureResult(diagnostics, err)
}

// RPM 4 reports a key ID. RPM 6 reports a fingerprint for known keys and
// an ID for unknown ones. Digests alone can still give a zero exit status.
var signerLine = regexp.MustCompile(`(?im)^[ \t]*(?:(?:Header|Legacy) )?(?:OpenPGP )?V[0-9]+ \S+ signature, key (?:ID |fingerprint: )([[:xdigit:]]+): (OK|NOKEY|BAD|NOTTRUSTED)$`)
var failedCheck = regexp.MustCompile(`: (BAD|NOTTRUSTED)\b`)

func signatureResult(output string, err error) error {
	var signer, missing string
	for _, match := range signerLine.FindAllStringSubmatch(output, -1) {
		switch match[2] {
		case "NOKEY":
			missing = match[1]
		case "OK":
			signer = match[1]
		case "BAD", "NOTTRUSTED":
			return fmt.Errorf("RPM signature from key %s failed verification, do not install this file", match[1])
		}
	}
	if failedCheck.MatchString(output) {
		return errors.New("RPM signature or digest check failed, do not install this file")
	}
	if missing != "" {
		return fmt.Errorf("RPM signing key %s is missing (NOKEY). Check the fingerprint of the vendor's key before importing it with sudo rpmkeys --import <file>", missing)
	}
	if strings.Contains(output, ": NOKEY") {
		return errors.New("RPM signing key is missing (NOKEY)")
	}
	if signer == "" && (err == nil || strings.Contains(output, "signature: NOTFOUND")) {
		return errors.New("unsigned RPM: DevEx requires a trusted RPM signature. Obtain a signed copy from the vendor")
	}
	if err != nil {
		return fmt.Errorf("RPM signature check failed, do not install this file: %w", err)
	}
	if strings.Contains(output, ": NOTFOUND") {
		return errors.New("RPM signature or digest missing, do not install this file")
	}
	return nil
}

const maxDownloadSize int64 = 4 << 30

var errTooLarge = errors.New("RPM download exceeds 4 GiB")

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
			err = e.Err
		}
		if strings.Contains(err.Error(), "Location header") {
			return errors.New("the server sent an invalid redirect")
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxDownloadSize {
		return errTooLarge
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
	return errors.Join(copyDownload(file, resp.Body, maxDownloadSize), file.Close())
}

func copyDownload(dst io.Writer, src io.Reader, limit int64) error {
	n, err := io.Copy(dst, io.LimitReader(src, limit+1))
	if n > limit {
		return errTooLarge
	}
	return err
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
				shown := sdk.ShownURL(action.Target)
				checks := f.verification
				checks.ChecksumURL = sdk.ShownOperand(checks.ChecksumURL)
				checks.SignatureURL = sdk.ShownOperand(checks.SignatureURL)
				desc.Downloads = append(desc.Downloads, sdk.PlannedDownload{URL: shown, Verification: checks, Detail: "must have " + signatureCheck})
				desc.Actions[i].Target = shown
			}
			desc.Actions[i].Detail = "verify " + f.verification.Checks(signatureCheck) + " for " + desc.Actions[i].Target
		}
	}
}

// Changes reports the checks in a dry run and the verified checksum on success.
func (files Files) Changes(packages []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(packages))
	for _, pkg := range packages {
		change := sdk.Change{Kind: "package", Action: action, Name: sdk.ShownOperand(pkg)}
		if f := files[pkg]; f != nil {
			change.Detail = f.result.Detail()
			if f.path == "" {
				change.Detail = map[string]any{"verification": f.verification.Checks(signatureCheck)}
			}
		}
		changes = append(changes, change)
	}
	return changes
}
