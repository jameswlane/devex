package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleEnsureInstalled ensures Mise (when no items are given) or requested tools are installed.
func (m *MisePlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateMiseSettings(settings); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		dryRun := cc != nil && cc.Options.DryRun
		changes := sdk.NewChanges(dryRun)
		if err := m.ensureInstalled(ctx, changes, settings); err != nil {
			return nil, err
		}
		if dryRun {
			return []sdk.Result{{Item: "mise", Status: sdk.StatusPlanned}}, nil
		}
		desc := changes.Description(m.Info().Name, sdk.CommandEnsureInstalled, nil)
		status := sdk.StatusInstalled
		if desc.AlreadySatisfied {
			status = sdk.StatusAlreadyInstalled
		}
		return []sdk.Result{{Item: "mise", Status: status}}, nil
	}

	if cc != nil && cc.Options.DryRun {
		return m.handleInstall(ctx, cc, items, settings)
	}

	resolved, err := m.resolveItems(items, settings)
	if err != nil {
		return nil, err
	}

	if !m.IsAvailable() {
		if err := m.ensureInstalled(ctx, sdk.NewChanges(false), settings); err != nil {
			return nil, err
		}
		addUserBinToPath()
		if !m.IsAvailable() {
			return nil, fmt.Errorf("mise was installed but is not on PATH; open a new shell and retry")
		}
	}

	already, missingItems, err := m.splitInstalled(ctx, items, resolved, settings)
	if err != nil {
		return nil, err
	}

	if len(missingItems) > 0 {
		if _, err := m.handleInstall(ctx, cc, missingItems, settings); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for idx, item := range resolved {
		if already[idx] {
			results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusAlreadyInstalled})
			continue
		}
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusInstalled,
			Changes: miseChanges(item.formatted, "installed"),
		})
	}
	return results, nil
}

// splitInstalled reports for each item whether its tools are installed, and
// returns the items to install.
func (m *MisePlugin) splitInstalled(ctx context.Context, items []MiseItem, resolved []resolvedMiseItem, settings MiseSettings) (already []bool, missing []MiseItem, err error) {
	installedIn := m.installedLookup(ctx, settings)
	already = make([]bool, len(resolved))
	for idx, item := range resolved {
		if already[idx], err = installedIn(item.global, item.primary); err != nil {
			return nil, nil, err
		}
		if !already[idx] {
			missing = append(missing, items[idx])
		}
	}
	return already, missing, nil
}

// handleDescribe reports what ensure-installed or install would change, from
// the same code path execution runs.
func (m *MisePlugin) handleDescribe(ctx context.Context, _ *sdk.CommandContext, targetCommand string, items []MiseItem, settings MiseSettings) (sdk.Description, error) {
	if err := validateMiseSettings(settings); err != nil {
		return sdk.Description{}, err
	}
	switch targetCommand {
	case sdk.CommandEnsureInstalled:
	case sdk.CommandInstall:
		if len(items) == 0 {
			return sdk.Description{}, sdk.ErrDescribeUnsupported
		}
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	var resolved []resolvedMiseItem
	if len(items) > 0 {
		var err error
		if resolved, err = m.resolveItems(items, settings); err != nil {
			return sdk.Description{}, err
		}
	}
	addUserBinToPath()
	changes := sdk.NewChanges(true)
	switch {
	case len(items) == 0 || !m.IsAvailable():
		if err := m.ensureInstalled(ctx, changes, settings); err != nil {
			return sdk.Description{}, err
		}
	case targetCommand == sdk.CommandEnsureInstalled:
		_, missing, err := m.splitInstalled(ctx, items, resolved, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		if len(missing) == 0 {
			resolved = nil
		} else if resolved, err = m.resolveItems(missing, settings); err != nil {
			return sdk.Description{}, err
		}
	}
	if len(resolved) > 0 {
		describeTools(ctx, changes, resolved, settings)
	}
	return changes.Description(m.Info().Name, targetCommand, nil), nil
}

// describeTools records what installing items' tools changes.
func describeTools(ctx context.Context, changes *sdk.Changes, resolved []resolvedMiseItem, settings MiseSettings) {
	var allDeps []MiseRuntimeDep
	for _, item := range resolved {
		allDeps = append(allDeps, item.runtimeDeps...)
	}
	missingDeps, unavailable := missingRuntimeDeps(ctx, allDeps)
	for _, dep := range missingDeps {
		_ = changes.Do(sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: dep.pkg,
			Scope:  sdk.ScopeSystem,
			Detail: fmt.Sprintf("install native runtime dependency %s with %s", dep.library, dep.manager),
		}, func() error { return nil })
	}
	for _, lib := range unavailable {
		changes.Note(fmt.Sprintf("%s was not found and no supported package manager is available", lib))
	}
	writeTarget := resolveWriteTargetTools(settings)
	for _, group := range groupFormattedByScope(resolved) {
		detail := "mise use --global"
		if !group.global {
			detail = "mise use"
		} else if writeTarget != "" {
			detail = "mise use --path " + writeTarget
		}
		_ = changes.Do(sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: strings.Join(group.specs, " "),
			Scope:  sdk.ScopeUser,
			Detail: detail,
		}, func() error { return nil })
	}
}

// ensureInstalled installs Mise when it is missing and configures shell
// integration (unless disabled by settings.shell_activation: false), running
// or only recording each change through changes.
func (m *MisePlugin) ensureInstalled(ctx context.Context, changes *sdk.Changes, settings MiseSettings) error {
	m.logger.Println("Checking if Mise is installed...")

	// Check if mise is already in PATH
	if miseOnPath(ctx) {
		m.logger.Success("Mise is already installed")
		if shellActivationEnabled(settings) {
			m.configureShell(changes)
		}
		return nil
	}

	// mise's install.sh is a POSIX script. On Windows the catalog installs mise through
	// its PowerShell installer (or winget alternative) before any mise tool, so
	// never fall back to the POSIX installer there.
	if targetOS == "windows" {
		if changes.Describing() {
			changes.Note("mise isn't installed; DevEx installs it before mise tools on Windows")
			return nil
		}
		return fmt.Errorf("mise is not installed or not on PATH; install it with 'devex install mise', then open a new terminal and retry")
	}

	if !changes.Describing() {
		m.logger.Println("Mise not found, installing...")
	}

	// Install Mise using the official installation script
	changes.Download(sdk.PlannedDownload{URL: sdk.MiseInstallScriptURL, Verification: sdk.MiseInstallVerification()})
	// The installer honors MISE_INSTALL_PATH, which the plugin inherits.
	destination := os.Getenv("MISE_INSTALL_PATH")
	if destination == "" {
		destination = "~/.local/bin/mise"
	}
	if err := changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionShell,
		Target: "sh <verified mise installer>",
		Scope:  sdk.ScopeUser,
		Detail: "installs mise to " + destination,
	}, func() error { return m.installMise(ctx) }); err != nil {
		return fmt.Errorf("failed to install Mise: %w", err)
	}

	if shellActivationEnabled(settings) {
		m.configureShell(changes)
	}

	if !changes.Describing() {
		m.logger.Success("Mise installed successfully")
	}
	return nil
}

// miseOnPath reports whether mise is reachable on PATH. Windows has no
// reliable `which`, so it uses a PATH lookup there.
func miseOnPath(ctx context.Context) bool {
	if targetOS == "windows" {
		return sdk.CommandExists("mise")
	}
	return sdk.ExecCommandWithContext(ctx, false, "which", "mise") == nil
}

// configureShell adds shell integration, warning instead of failing.
func (m *MisePlugin) configureShell(changes *sdk.Changes) {
	if err := m.configureShellIntegration(changes); err != nil {
		m.logger.Warning("Failed to configure shell integration: %v", err)
		m.logger.Println("You may need to manually add Mise to your shell configuration")
		changes.Note(fmt.Sprintf("Shell integration was not configured (%v); add `mise activate` to your shell config yourself", err))
	}
}

// maxMiseInstallerSize bounds the downloaded installer script.
const maxMiseInstallerSize = 5 * 1024 * 1024

// installMise installs Mise using the official installation script after
// verifying its signature from mise's pinned release key.
func (m *MisePlugin) installMise(ctx context.Context) error {
	return m.installMiseFrom(ctx, sdk.MiseInstallScriptURL, sdk.MiseInstallVerification())
}

type installerDownloadError struct{ err error }

func (e *installerDownloadError) Error() string { return e.err.Error() }
func (e *installerDownloadError) Unwrap() error { return e.err }

func downloadMiseInstaller(ctx context.Context, source, destination string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return &installerDownloadError{fmt.Errorf("failed to create installer request: %w", err)}
	}
	response, err := (&http.Client{Timeout: 60 * time.Second}).Do(request)
	if err != nil {
		return &installerDownloadError{fmt.Errorf("failed to download the Mise installer: %w", err)}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return &installerDownloadError{fmt.Errorf("failed to download the Mise installer: HTTP %d", response.StatusCode)}
	}
	script, err := os.OpenFile(destination, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return &installerDownloadError{fmt.Errorf("failed to open installer file: %w", err)}
	}
	written, copyErr := io.Copy(script, io.LimitReader(response.Body, maxMiseInstallerSize+1))
	closeErr := script.Close()
	if copyErr != nil {
		return &installerDownloadError{fmt.Errorf("failed to download the Mise installer: %w", copyErr)}
	}
	if closeErr != nil {
		return &installerDownloadError{fmt.Errorf("failed to write the Mise installer: %w", closeErr)}
	}
	if written > maxMiseInstallerSize {
		return &installerDownloadError{fmt.Errorf("the Mise installer exceeds %d bytes", maxMiseInstallerSize)}
	}
	return nil
}

// installMiseFrom downloads the installer, verifies it, and only then runs it.
// The verified script checks the mise binary against the checksums it embeds.
func (m *MisePlugin) installMiseFrom(ctx context.Context, scriptURL string, verification sdk.ArtifactVerification) error {
	m.logger.Println("Downloading and verifying the Mise installer...")

	script, err := os.CreateTemp("", "devex-mise-install-*.sh")
	if err != nil {
		return fmt.Errorf("failed to create installer file: %w", err)
	}
	if err := script.Close(); err != nil {
		_ = os.Remove(script.Name())
		return fmt.Errorf("failed to prepare installer file: %w", err)
	}
	defer func() { _ = os.Remove(script.Name()) }()

	result, err := sdk.FetchArtifact(ctx, scriptURL, script.Name(), verification, sdk.ArtifactFetchOptions{NoCache: true}, downloadMiseInstaller)
	if err != nil {
		if dlErr, ok := errors.AsType[*installerDownloadError](err); ok {
			return dlErr.err
		}
		return fmt.Errorf("mise installer verification failed; not running it: %w", err)
	}
	if !result.SignatureVerified && !result.ChecksumVerified {
		return fmt.Errorf("mise installer verification was skipped; not running it")
	}
	m.logger.Println("Verified the Mise installer (checksum=%t signature=%t)", result.ChecksumVerified, result.SignatureVerified)

	if err := sdk.ExecCommandWithContext(ctx, false, "sh", script.Name()); err != nil {
		return fmt.Errorf("failed to install Mise: %w", err)
	}
	return nil
}

// configureShellIntegration configures shell integration for Mise.
func (m *MisePlugin) configureShellIntegration(changes *sdk.Changes) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	shell, err := sdk.SafeGetEnvWithDefault("SHELL", "/bin/bash")
	if err != nil {
		m.logger.Warning("SHELL environment variable validation failed: %v, using default", err)
		shell = "/bin/bash"
	}

	shellName := filepath.Base(shell)

	switch shellName {
	case "bash":
		return m.configureBashIntegration(changes, homeDir)
	case "zsh":
		return m.configureZshIntegration(changes, homeDir)
	case "fish":
		return m.configureFishIntegration(changes, homeDir)
	default:
		return fmt.Errorf("unsupported shell: %s", shellName)
	}
}

// configureBashIntegration configures Mise integration for Bash.
func (m *MisePlugin) configureBashIntegration(changes *sdk.Changes, homeDir string) error {
	bashrcPath := filepath.Join(homeDir, ".bashrc")
	bashProfilePath := filepath.Join(homeDir, ".bash_profile")

	if m.isAlreadyConfigured(bashrcPath) || m.isAlreadyConfigured(bashProfilePath) {
		return nil
	}

	config := `
# Mise configuration
if command -v mise >/dev/null 2>&1; then
  eval "$(mise activate bash)"
elif [ -x "$HOME/.local/bin/mise" ]; then
  eval "$("$HOME/.local/bin/mise" activate bash)"
fi
`

	return m.appendActivation(changes, bashrcPath, config)
}

// configureZshIntegration configures Mise integration for Zsh.
func (m *MisePlugin) configureZshIntegration(changes *sdk.Changes, homeDir string) error {
	zshrcPath := filepath.Join(homeDir, ".zshrc")

	if m.isAlreadyConfigured(zshrcPath) {
		return nil
	}

	config := `
# Mise configuration
if command -v mise >/dev/null 2>&1; then
  eval "$(mise activate zsh)"
elif [ -x "$HOME/.local/bin/mise" ]; then
  eval "$("$HOME/.local/bin/mise" activate zsh)"
fi
`

	return m.appendActivation(changes, zshrcPath, config)
}

// configureFishIntegration configures Mise integration for Fish.
func (m *MisePlugin) configureFishIntegration(changes *sdk.Changes, homeDir string) error {
	fishConfigDir := filepath.Join(homeDir, ".config", "fish")
	configPath := filepath.Join(fishConfigDir, "config.fish")

	if m.isAlreadyConfigured(configPath) {
		return nil
	}

	config := `
# Mise configuration
if command -v mise >/dev/null 2>&1
  mise activate fish | source
else if test -x "$HOME/.local/bin/mise"
  "$HOME/.local/bin/mise" activate fish | source
end
`

	return m.appendActivation(changes, configPath, config, func() error {
		if err := os.MkdirAll(fishConfigDir, 0o755); err != nil {
			return fmt.Errorf("failed to create fish config directory: %w", err)
		}
		return nil
	})
}

// appendActivation appends mise activation to an rc file through changes,
// running prepare first.
func (m *MisePlugin) appendActivation(changes *sdk.Changes, filePath, content string, prepare ...func() error) error {
	return changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionFile,
		Target: filePath,
		Scope:  sdk.ScopeUser,
		Detail: "append mise activation",
	}, func() error {
		for _, step := range prepare {
			if err := step(); err != nil {
				return err
			}
		}
		return m.appendToFile(filePath, content)
	})
}

// isAlreadyConfigured checks if Mise is already configured in a shell file.
func (m *MisePlugin) isAlreadyConfigured(filePath string) bool {
	content, err := os.ReadFile(filePath)
	if err != nil {
		return false
	}

	return strings.Contains(string(content), "mise activate") || strings.Contains(string(content), "eval \"$(mise")
}

// appendToFile appends content to a file.
func (m *MisePlugin) appendToFile(filePath, content string) error {
	file, err := os.OpenFile(filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("failed to open file %s: %w", filePath, err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			fmt.Printf("Warning: failed to close file: %v\n", closeErr)
		}
	}()

	if _, err := file.WriteString(content); err != nil {
		return fmt.Errorf("failed to write to file %s: %w", filePath, err)
	}

	return nil
}
