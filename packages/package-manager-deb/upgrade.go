package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// installedPackage is the version an upgrade replaces.
type installedPackage struct {
	name    string
	version string
	// digest is the SHA256 of the .deb it was installed from, or "" when none
	// was recorded.
	digest string
}

// comparePackage reads which installed package debFile would replace; previous
// is nil when none is installed. same reports that an unpinned URL served the
// very file the package was installed from.
func (d *DebInstaller) comparePackage(ctx context.Context, item DebItem, debFile string, verification sdk.ArtifactVerification) (previous *installedPackage, same bool, err error) {
	fields, err := sdk.ExecCommandOutputWithContext(ctx, "dpkg-deb", "-W", "--showformat=${Package}\t${Version}\n", debFile)
	if err != nil {
		return nil, false, fmt.Errorf("failed to read the package name of %s: %w", debFile, err)
	}
	name, newVersion, _ := strings.Cut(strings.TrimSpace(fields), "\t")
	if err := d.validatePackageName(name); err != nil {
		return nil, false, fmt.Errorf("%s has an invalid package name %q: %w", debFile, name, err)
	}
	installed, version, err := d.packageState(ctx, name)
	if err != nil {
		return nil, false, fmt.Errorf("failed to check installation status of %s: %w", name, err)
	}
	if !installed {
		return nil, false, nil
	}
	previous = &installedPackage{name: name, version: version}
	if item.URL == "" {
		return previous, false, nil
	}
	recorded, ok, err := sdk.InstalledArtifactPin(pluginName, item.itemID())
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return previous, false, nil
	}
	previous.digest = recorded.SHA256
	if previous.digest == "" || sdk.PinOf(item.URL, verification).IsPinned() {
		return previous, false, nil
	}
	digest, err := fileDigest(debFile)
	if err != nil {
		return nil, false, err
	}
	// The version check catches a package changed outside DevEx since.
	return previous, digest == previous.digest && version == newVersion, nil
}

// record is recordPackage for an install that a missing record must not fail.
func (d *DebInstaller) record(item DebItem, debFile string, verification sdk.ArtifactVerification, verified sdk.VerificationResult, noCache bool) {
	if err := recordPackage(item, debFile, verification, verified, noCache); err != nil {
		d.logger.Warning("could not record the installed artifact for %s: %v", item.itemID(), err)
	}
}

// recordPackage stores what item was installed from. An item whose URL can
// serve another file later records the digest of the file it got, so the next
// upgrade can tell whether the URL serves a new one, and keeps the file so a
// failed upgrade can go back to it.
func recordPackage(item DebItem, debFile string, verification sdk.ArtifactVerification, verified sdk.VerificationResult, noCache bool) error {
	previous, _, err := sdk.InstalledArtifactPin(pluginName, item.itemID())
	if err != nil {
		return err
	}
	pin := sdk.InstalledPin(item.URL, verification, verified)
	if !pin.IsPinned() || pin.Checksum != "" {
		if pin.SHA256, err = fileDigest(debFile); err != nil {
			return err
		}
		if !noCache {
			sdk.KeepArtifact(debFile, pin.SHA256)
		}
	}
	if err := sdk.RecordArtifactPin(pluginName, item.itemID(), pin); err != nil {
		return err
	}
	if previous.SHA256 != pin.SHA256 {
		sdk.DropArtifact(previous.SHA256)
	}
	return nil
}

// restorePackage puts the previous version back after dpkg failed to install
// the new one, and returns cause with what became of the package.
func (d *DebInstaller) restorePackage(ctx context.Context, previous installedPackage, cause error) error {
	// A canceled upgrade must still end with a working package.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	if d.hasVersion(ctx, previous) {
		return fmt.Errorf("%w; %s %s is still installed", cause, previous.name, previous.version)
	}
	broken := func(reason string) error {
		return fmt.Errorf("%w; %s %s could not be put back: %s; run 'sudo dpkg --configure -a', or install the package again", cause, previous.name, previous.version, reason)
	}
	if previous.digest == "" {
		return broken("DevEx has no copy of its package")
	}
	temporary, err := os.CreateTemp("", "devex-previous-*.deb")
	if err != nil {
		return broken(err.Error())
	}
	path := temporary.Name()
	_ = temporary.Close()
	defer d.cleanupTempFile(path)
	if _, err := sdk.FetchArtifact(ctx, previous.name, path, sdk.ArtifactVerification{SHA256: previous.digest}, sdk.ArtifactFetchOptions{Offline: true}, nil); err != nil {
		return broken("DevEx has no copy of its package")
	}
	d.logger.Warning("Installation failed, putting %s %s back...", previous.name, previous.version)
	if err := sdk.ExecCommandWithContext(ctx, true, "dpkg", "-i", path); err != nil {
		return broken(err.Error())
	}
	if !d.hasVersion(ctx, previous) {
		return broken("dpkg does not report it as installed")
	}
	return fmt.Errorf("%w; %s %s was put back", cause, previous.name, previous.version)
}

func (d *DebInstaller) hasVersion(ctx context.Context, pkg installedPackage) bool {
	installed, version, err := d.packageState(ctx, pkg.name)
	return err == nil && installed && version == pkg.version
}

func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
