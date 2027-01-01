package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const extensionLimit = 32 << 20

// ExtensionManager resolves bundles without writing or executing native tools.
// Fetch is injectable; tests never need the public extension service.
type ExtensionManager struct {
	Fetch func(context.Context, string) ([]byte, error)
}

type extensionDeclaration struct {
	ShellVersion string          `json:"shell_version"`
	Extensions   []extensionSpec `json:"extensions"`
}
type extensionSpec struct {
	UUID string `json:"uuid"`
	// Name is what people call the extension. Output shows it before the UUID.
	Name     string             `json:"name,omitempty"`
	Archive  string             `json:"archive,omitempty"`
	Settings []extensionSetting `json:"settings,omitempty"`
}
type extensionSetting struct {
	Schema string `json:"schema"`
	Key    string `json:"key"`
	Value  string `json:"value"`
}
type extensionBundle struct {
	spec extensionSpec
	data []byte
	path string
}

// extensionStep is one record of the plan, with the extension it is for.
type extensionStep struct {
	spec    extensionSpec
	command []string
}
type extensionPlan struct {
	steps   []extensionStep
	bundles []extensionBundle
	shell   string
}

// extensionBundleRecord marks the plan record that says which bundle is
// cached. It is not a command.
const extensionBundleRecord = "extension-bundle"

// label is how output names the extension: "name (UUID)", or the UUID of an
// extension without a name.
func (spec extensionSpec) label() string {
	if spec.Name == "" {
		return spec.UUID
	}
	return spec.Name + " (" + spec.UUID + ")"
}

// validateName keeps a name on one line and free of characters that can hide
// or reorder the text around it.
func (spec extensionSpec) validateName() error {
	if spec.Name == "" {
		return nil
	}
	if strings.TrimSpace(spec.Name) != spec.Name || strings.ContainsFunc(spec.Name, func(r rune) bool { return !unicode.IsGraphic(r) }) {
		return fmt.Errorf("extension %s has the invalid name %q: use one line of visible characters, without spaces around it", spec.UUID, spec.Name)
	}
	return nil
}

func (plan *extensionPlan) add(spec extensionSpec, commands ...[]string) {
	for _, command := range commands {
		plan.steps = append(plan.steps, extensionStep{spec: spec, command: command})
	}
}

// encode returns the plan that describe prints and --expected-plan hashes.
func (plan *extensionPlan) encode() ([]byte, error) {
	commands := make([][]string, 0, len(plan.steps))
	for _, step := range plan.steps {
		commands = append(commands, step.command)
	}
	return json.Marshal(commands)
}

// accept refuses a plan other than the one whose hash was accepted.
func (plan *extensionPlan) accept(expected string) error {
	data, err := plan.encode()
	if err != nil {
		return err
	}
	if expected != fmt.Sprintf("%x", sha256.Sum256(data)) {
		return fmt.Errorf("extension plan changed; preview and confirm again")
	}
	return nil
}

// changes lists the extensions the plan installs.
func (plan *extensionPlan) changes() []sdk.Change {
	changes := make([]sdk.Change, 0, len(plan.bundles))
	for _, bundle := range plan.bundles {
		change := sdk.Change{Kind: "extension", Action: "install", Name: bundle.spec.UUID}
		if bundle.spec.Name != "" {
			change.Detail = map[string]any{"name": bundle.spec.Name}
		}
		changes = append(changes, change)
	}
	return changes
}

// named returns separator and the extension's label, or nothing for an
// extension without a name: its commands already show the UUID.
func (step extensionStep) named(separator string) string {
	if step.spec.Name == "" {
		return ""
	}
	return separator + step.spec.label()
}

// preview says what installing would do, one line for each change.
func (plan *extensionPlan) preview() []string {
	paths := map[string]string{}
	for _, bundle := range plan.bundles {
		paths[bundle.spec.UUID] = bundle.path
	}
	lines := make([]string, 0, len(plan.steps))
	for _, step := range plan.steps {
		if step.command[0] == extensionBundleRecord {
			lines = append(lines, fmt.Sprintf("Would save extension %s from %s to %s", step.spec.label(), shownArgument(step.command[2]), shownArgument(paths[step.spec.UUID])))
			continue
		}
		words := make([]string, 0, len(step.command))
		for _, argument := range step.command {
			words = append(words, shownArgument(argument))
		}
		lines = append(lines, "Would run "+strings.Join(words, " ")+step.named(" for "))
	}
	return lines
}

// shownArgument quotes an argument that could be read as several ones, or that
// has characters a terminal would act on.
func shownArgument(argument string) string {
	special := func(r rune) bool {
		return !unicode.IsGraphic(r) || unicode.IsSpace(r) || strings.ContainsRune("\"'`\\", r)
	}
	if argument == "" || strings.ContainsFunc(argument, special) {
		return strconv.QuoteToGraphic(argument)
	}
	return argument
}

func NewExtensionManager() *ExtensionManager { return &ExtensionManager{Fetch: fetchExtension} }

func fetchExtension(ctx context.Context, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("extension download: HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, extensionLimit+1))
	if len(data) > extensionLimit {
		return nil, fmt.Errorf("extension response exceeds 32 MiB")
	}
	return data, err
}

var extensionUUID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@+-]*$`)
var shellNumber = regexp.MustCompile(`^([0-9]+)(?:\.([0-9]+))?(?:\.[0-9]+)?$`)

// GNOME 40+ compatibility is major-based; older shells use major.minor.
func shellCompatibility(version string) (string, error) {
	match := shellNumber.FindStringSubmatch(version)
	if match == nil {
		return "", fmt.Errorf("invalid GNOME Shell version %q", version)
	}
	major, err := strconv.Atoi(match[1])
	if err != nil {
		return "", err
	}
	if major >= 40 {
		return match[1], nil
	}
	if match[2] == "" {
		return "", fmt.Errorf("legacy Shell version requires major.minor")
	}
	return match[1] + "." + match[2], nil
}

// extensionSite serves every extension without a local archive.
const extensionSite = "https://extensions.gnome.org"

func extensionInfoURL(uuid, shellVersion string) string {
	return extensionSite + "/extension-info/?" + url.Values{"uuid": {uuid}, "shell_version": {shellVersion}}.Encode()
}

// describeRemote records what an extension without a local archive downloads
// and changes, without a request: only the site knows the release it would
// answer with, so the bundle's URL has no version.
func (plan *extensionPlan) describeRemote(changes *sdk.Changes, spec extensionSpec, shellVersion string) {
	bundle := extensionSite + "/download-extension/" + url.PathEscape(spec.UUID) + ".shell-extension.zip"
	changes.Download(sdk.PlannedDownload{URL: extensionInfoURL(spec.UUID, shellVersion)})
	changes.Download(sdk.PlannedDownload{URL: bundle})
	plan.add(spec, []string{"gnome-extensions", "install", "--force", bundle}, []string{"gnome-extensions", "enable", spec.UUID})
	for _, setting := range spec.Settings {
		plan.add(spec, []string{"gsettings", "set", setting.Schema, setting.Key, setting.Value})
	}
}

// resolve reads the declaration and downloads the bundles it needs. With
// describing, it downloads nothing and records those bundles there instead.
func (em *ExtensionManager) resolve(ctx context.Context, filename string, describing *sdk.Changes) (*extensionPlan, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	var declaration extensionDeclaration
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&declaration); err != nil {
		return nil, fmt.Errorf("extension declaration: %w", err)
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return nil, fmt.Errorf("extension declaration must contain one JSON value")
	}
	shell, err := shellCompatibility(declaration.ShellVersion)
	if err != nil {
		return nil, err
	}
	if len(declaration.Extensions) == 0 {
		return nil, fmt.Errorf("declare at least one extension")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	plan := &extensionPlan{shell: shell}
	seen := map[string]bool{}
	for _, spec := range declaration.Extensions {
		if !extensionUUID.MatchString(spec.UUID) || seen[spec.UUID] {
			return nil, fmt.Errorf("invalid or duplicate extension UUID %q", spec.UUID)
		}
		seen[spec.UUID] = true
		if err = spec.validateName(); err != nil {
			return nil, err
		}
		for _, setting := range spec.Settings {
			if setting.Schema == "" || strings.HasPrefix(setting.Schema, "-") || setting.Key == "" || strings.HasPrefix(setting.Key, "-") {
				return nil, fmt.Errorf("extension %s requires schema and key", spec.label())
			}
		}
		if spec.Archive == "" && describing != nil {
			plan.describeRemote(describing, spec, declaration.ShellVersion)
			continue
		}
		source := spec.Archive
		var bundle []byte
		if source != "" {
			if !filepath.IsAbs(source) {
				source = filepath.Join(filepath.Dir(filename), source)
			}
			source, err = filepath.Abs(source)
			if err != nil {
				return nil, err
			}
			file, openErr := os.Open(source)
			if openErr != nil {
				return nil, openErr
			}
			bundle, err = io.ReadAll(io.LimitReader(file, extensionLimit+1))
			_ = file.Close()
		} else {
			var details []byte
			details, err = em.Fetch(ctx, extensionInfoURL(spec.UUID, declaration.ShellVersion))
			if err != nil {
				return nil, fmt.Errorf("resolve %s: %w", spec.label(), err)
			}
			var info struct {
				UUID        string `json:"uuid"`
				DownloadURL string `json:"download_url"`
			}
			if err = json.Unmarshal(details, &info); err != nil {
				return nil, err
			}
			if info.UUID != spec.UUID || info.DownloadURL == "" {
				return nil, fmt.Errorf("no compatible release for %s on Shell %s", spec.label(), shell)
			}
			base, _ := url.Parse(extensionSite)
			relative, parseErr := url.Parse(info.DownloadURL)
			if parseErr != nil {
				return nil, parseErr
			}
			resolved := base.ResolveReference(relative)
			if resolved.Scheme != "https" || resolved.Host != "extensions.gnome.org" {
				return nil, fmt.Errorf("untrusted extension download URL")
			}
			source = resolved.String()
			bundle, err = em.Fetch(ctx, source)
		}
		if err != nil {
			return nil, err
		}
		if len(bundle) > extensionLimit {
			return nil, fmt.Errorf("extension archive exceeds 32 MiB")
		}
		if err = validateExtensionArchive(bundle, spec, shell); err != nil {
			return nil, err
		}
		hash := fmt.Sprintf("%x", sha256.Sum256(bundle))
		path := filepath.Join(cache, "devex", "gnome-extensions", hash+".zip")
		plan.add(spec, []string{extensionBundleRecord, spec.label(), source, hash, shell}, []string{"gnome-extensions", "install", "--force", path}, []string{"gnome-extensions", "enable", spec.UUID})
		for _, setting := range spec.Settings {
			command := []string{"gsettings"}
			zipReader, _ := zip.NewReader(bytes.NewReader(bundle), int64(len(bundle)))
			for _, entry := range zipReader.File {
				if entry.Name == "schemas/gschemas.compiled" {
					dataHome := os.Getenv("XDG_DATA_HOME")
					if dataHome == "" {
						home, homeErr := os.UserHomeDir()
						if homeErr != nil {
							return nil, homeErr
						}
						dataHome = filepath.Join(home, ".local", "share")
					}
					command = append(command, "--schemadir", filepath.Join(dataHome, "gnome-shell", "extensions", spec.UUID, "schemas"))
					break
				}
			}
			command = append(command, "set", setting.Schema, setting.Key, setting.Value)
			plan.add(spec, command)
		}
		plan.bundles = append(plan.bundles, extensionBundle{spec: spec, data: bundle, path: path})
	}
	return plan, nil
}

func validateExtensionArchive(data []byte, spec extensionSpec, shell string) error {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("invalid extension zip: %w", err)
	}
	found := false
	for _, file := range reader.File {
		if strings.Contains(file.Name, `\`) || strings.HasPrefix(file.Name, "/") || strings.Contains("/"+file.Name+"/", "/../") || file.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe extension archive entry %q", file.Name)
		}
		if file.Name != "metadata.json" {
			continue
		}
		if found {
			return fmt.Errorf("duplicate extension metadata")
		}
		found = true
		stream, openErr := file.Open()
		if openErr != nil {
			return openErr
		}
		metadata, readErr := io.ReadAll(io.LimitReader(stream, 1<<20))
		_ = stream.Close()
		if readErr != nil {
			return readErr
		}
		var info struct {
			UUID     string   `json:"uuid"`
			Versions []string `json:"shell-version"`
		}
		if err = json.Unmarshal(metadata, &info); err != nil {
			return err
		}
		if info.UUID != spec.UUID {
			return fmt.Errorf("extension archive UUID mismatch: wanted %s, got %s", spec.label(), info.UUID)
		}
		compatible := false
		for _, version := range info.Versions {
			key, e := shellCompatibility(version)
			if e == nil && key == shell {
				compatible = true
			}
		}
		if !compatible {
			return fmt.Errorf("extension %s incompatible with Shell %s", spec.label(), shell)
		}
	}
	if !found {
		return fmt.Errorf("extension archive lacks metadata.json")
	}
	return nil
}

func (em *ExtensionManager) Describe(ctx context.Context, filename string) ([]byte, error) {
	if strings.TrimSpace(filename) == "" {
		return nil, fmt.Errorf("declare extensions with --extensions FILE; preview with describe install-extensions")
	}
	plan, err := em.resolve(ctx, filename, nil)
	if err != nil {
		return nil, err
	}
	return plan.encode()
}

// Preview resolves the plan that InstallExtensions would run, without writing
// or executing anything. An accepted hash is checked when there is one.
func (em *ExtensionManager) Preview(ctx context.Context, filename, expected string) (*extensionPlan, error) {
	if strings.TrimSpace(filename) == "" {
		return nil, fmt.Errorf("declare extensions with --extensions FILE; preview with describe install-extensions")
	}
	plan, err := em.resolve(ctx, filename, nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(expected) != "" {
		if err := plan.accept(expected); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

// InstallExtensions requires the hash of an explicit, side-effect-free preview.
// It reports each extension it works on to progress.
func (em *ExtensionManager) InstallExtensions(ctx context.Context, filename, expected string, progress func(message string, percent int)) ([]sdk.Change, error) {
	if strings.TrimSpace(filename) == "" {
		return nil, fmt.Errorf("declare extensions with --extensions FILE; preview with describe install-extensions")
	}
	if strings.TrimSpace(expected) == "" {
		return nil, fmt.Errorf("extension installation requires accepted --expected-plan HASH; preview with describe install-extensions")
	}
	plan, err := em.resolve(ctx, filename, nil)
	if err != nil {
		return nil, err
	}
	if err = plan.accept(expected); err != nil {
		return nil, err
	}
	output, err := exec.CommandContext(ctx, "gdbus", "call", "--session", "--dest", "org.gnome.Shell", "--object-path", "/org/gnome/Shell", "--method", "org.freedesktop.DBus.Properties.Get", "org.gnome.Shell", "ShellVersion").Output()
	if err != nil {
		return nil, fmt.Errorf("detect running GNOME Shell version through session D-Bus: %w", err)
	}
	version := regexp.MustCompile(`^\(<'([^']+)'>,\)\s*$`).FindStringSubmatch(string(output))
	if version == nil {
		return nil, fmt.Errorf("unrecognized running GNOME Shell version response %q", string(output))
	}
	running, err := shellCompatibility(version[1])
	if err != nil {
		return nil, err
	}

	if running != plan.shell {
		return nil, fmt.Errorf("running GNOME Shell %s differs from accepted %s", running, plan.shell)
	}
	for _, bundle := range plan.bundles {
		if err = os.MkdirAll(filepath.Dir(bundle.path), 0o700); err != nil {
			return nil, err
		}
		file, createErr := os.CreateTemp(filepath.Dir(bundle.path), "bundle-*.zip")
		if createErr != nil {
			return nil, createErr
		}
		name := file.Name()
		_, err = file.Write(bundle.data)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(name, bundle.path)
		}
		if err != nil {
			_ = os.Remove(name)
			return nil, err
		}
	}
	for i, step := range plan.steps {
		command := step.command
		if command[0] == extensionBundleRecord {
			progress("Installing extension "+step.spec.label(), 100*i/len(plan.steps))
			continue
		}
		cmd := exec.CommandContext(ctx, command[0], command[1:]...)
		output, err = cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("extension operation %v%s failed: %w: %s; earlier changes remain; log out and back in, then retry the accepted plan if Shell has not discovered a newly installed extension", command, step.named(" for "), err, strings.TrimSpace(string(output)))
		}
	}
	for _, bundle := range plan.bundles {
		progress("Installed extension "+bundle.spec.label(), 100)
	}
	fmt.Fprintln(os.Stderr, "Extensions installed and enable requested. Log out and back in to load new or replaced code (required on Wayland); no session restart was performed.")
	return plan.changes(), nil
}
