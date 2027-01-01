package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/devcontainer"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// NewDevcontainerCmd creates the devcontainer command group.
func NewDevcontainerCmd(_ types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:          "devcontainer",
		Short:        "Generate a Development Container from your DevEx configuration",
		SilenceUsage: true,
	}
	cmd.AddCommand(newDevcontainerGenerateCmd(settings))
	return cmd
}

func newDevcontainerGenerateCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		dir    string
		image  string
		user   string
		name   string
		apps   []string
		dryRun bool
		force  bool
		format string
	)
	cmd := &cobra.Command{
		Use:   "generate",
		Short: "Write .devcontainer/devcontainer.json and a Dockerfile",
		Long: `Generate a Development Container (https://containers.dev) for a project from
your DevEx applications: your configured defaults, or the applications named
with --apps.

Language runtimes and tools (Go, Node.js, Python, Rust, Ruby, Java, GitHub
CLI, git, Docker) become official Dev Container Features. Plain apt packages
become one apt-get layer in the Dockerfile. Applications that belong on the
host (desktop apps, flatpak and snap packages, apt packages from third-party
repositories, applications with setup hooks) are left out and listed with the
reason, so you can add them yourself.

Any base image must be Debian or Ubuntu based. DevEx reads the distribution
and release from the --image name (such as debian:13 or node:24-trixie) to
pick each application's install option. When an image name does not identify
the distribution (such as ghcr.io/acme/dev:1), DevEx only uses options that
work on both Debian and Ubuntu, on any CPU architecture. Applications whose
options do not match the image are left out too. The Dockerfile switches to
root for the apt layer and creates the --remote-user (default vscode) at
build time if the image does not already have that user.

Nothing is mounted from the host: no SSH keys, credentials or home
directory. Existing files are never overwritten without --force.`,
		Example: `  # Preview for the configured defaults
  devex devcontainer generate --dry-run

  # Generate for chosen applications on another base image
  devex devcontainer generate --apps Go,Node.js,curl --image mcr.microsoft.com/devcontainers/base:debian-12`,
		Annotations:  map[string]string{catalogAnnotation: catalogRequired},
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if format != "table" && format != "json" {
				return fmt.Errorf("unsupported format %q; use table or json", format)
			}
			selected, err := devcontainerApps(cmd.Context(), settings, apps, image)
			if err != nil {
				return err
			}
			result, err := devcontainer.Generate(selected, devcontainer.Options{Name: name, Image: image, RemoteUser: user})
			if err != nil {
				return err
			}
			spec, err := result.Marshal()
			if err != nil {
				return err
			}
			if err := devcontainer.Validate(spec); err != nil {
				return err
			}
			target := filepath.Join(dir, ".devcontainer")
			files := []devcontainerFile{
				{path: filepath.Join(target, "devcontainer.json"), data: spec},
				{path: filepath.Join(target, "Dockerfile"), data: []byte(result.Dockerfile)},
			}
			if !dryRun {
				if err := writeDevcontainer(target, files, force); err != nil {
					return err
				}
			}
			if format == "json" {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(struct {
					devcontainer.Result
					Directory string `json:"directory"`
					DryRun    bool   `json:"dry_run"`
				}{result, target, dryRun})
			}
			out := cmd.OutOrStdout()
			if dryRun {
				fmt.Fprintf(out, "Would write %s:\n\n%s\nand Dockerfile:\n\n%s\n", filepath.Join(target, "devcontainer.json"), spec, result.Dockerfile)
			} else {
				fmt.Fprintf(out, "Wrote %s and %s\n", filepath.Join(target, "devcontainer.json"), filepath.Join(target, "Dockerfile"))
			}
			fmt.Fprintf(out, "Included: %s\n", strings.Join(result.Included, ", "))
			for _, skipped := range result.Skipped {
				fmt.Fprintf(out, "Skipped %s: %s\n", skipped.App, skipped.Reason)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "dir", ".", "Project directory to write .devcontainer into")
	cmd.Flags().StringVar(&image, "image", devcontainer.DefaultImage, "Base image")
	cmd.Flags().StringVar(&user, "remote-user", devcontainer.DefaultRemoteUser, "Non-root user editors connect as; created in the Dockerfile unless the base image provides it")
	cmd.Flags().StringVar(&name, "name", "DevEx", "Container name shown by editors")
	cmd.Flags().StringSliceVar(&apps, "apps", nil, "Applications to include (default: your configured defaults)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print the files without writing them")
	cmd.Flags().BoolVar(&force, "force", false, "Replace existing generated files")
	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json)")
	return cmd
}

// devcontainerApps selects the named applications, or the configured defaults.
// Whether an application can be installed is left to devcontainer.Generate,
// which knows the container's platform; this computer's does not matter.
func devcontainerApps(ctx context.Context, settings config.CrossPlatformSettings, names []string, image string) ([]types.CrossPlatformApp, error) {
	if len(names) > 0 {
		// Feature-backed runtimes need no catalog entry.
		var apps []types.CrossPlatformApp
		var lookup []string
		for _, name := range names {
			if devcontainer.HasFeature(name) {
				apps = append(apps, types.CrossPlatformApp{Name: strings.TrimSpace(name)})
				continue
			}
			lookup = append(lookup, name)
		}
		if len(lookup) > 0 {
			known, err := devcontainerCatalog(ctx, settings, image)
			if err != nil {
				return nil, err
			}
			found, err := findApplications(known, lookup, image)
			if err != nil {
				return nil, err
			}
			for _, app := range found {
				chosen, err := preferContainerOption(app, image)
				if err != nil {
					return nil, err
				}
				apps = append(apps, chosen)
			}
		}
		return containerSelection(apps, image)
	}
	known, err := devcontainerCatalog(ctx, settings, image)
	if err != nil {
		return nil, err
	}
	var defaults []types.CrossPlatformApp
	for _, app := range known {
		if app.Default {
			defaults = append(defaults, app)
		}
	}
	if len(defaults) == 0 {
		return nil, errors.New("no default applications are configured; name them with --apps")
	}
	return containerSelection(defaults, image)
}

func containerSelection(apps []types.CrossPlatformApp, image string) ([]types.CrossPlatformApp, error) {
	choices, err := channels.ConflictChoices(viper.GetViper())
	if err != nil {
		return nil, err
	}
	selected, _, err := agentapi.ResolveSelection(apps, choices, func(omit map[string]bool) ([]types.CrossPlatformApp, error) {
		return slices.DeleteFunc(slices.Clone(apps), func(app types.CrossPlatformApp) bool { return omit[normalizeInstallLookup(app.Name)] }), nil
	})
	if err != nil {
		return nil, err
	}
	checked := slices.Clone(selected)
	for i, app := range checked {
		opts := slices.Clone(containerOptions(app, image))
		for j := range opts {
			opts[j].Platforms = nil
		}
		checked[i].Install = opts
	}
	for _, c := range agentapi.DetectConflicts(checked) {
		if c.File == "" {
			return nil, fmt.Errorf("%s: choose one application with --apps or conflict_choices", c.Title())
		}
	}
	return selected, nil
}

// devcontainerCatalog returns the catalog with the definitions from the
// config's `applications:` list merged in. agentapi.ConfiguredApplications
// does the same but refuses a list naming an application that this computer
// cannot install.
func devcontainerCatalog(ctx context.Context, settings config.CrossPlatformSettings, image string) ([]types.CrossPlatformApp, error) {
	known := settings.GetAllApps()
	if !viper.IsSet("applications") {
		return known, nil
	}
	data, err := yaml.Marshal(config.ApplicationsList())
	if err != nil {
		return nil, fmt.Errorf("invalid applications: %w", err)
	}
	var entries []yaml.Node
	if err := yaml.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("applications must be a list: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Kind == yaml.ScalarNode && entry.Tag == "!!str" {
			names = append(names, entry.Value)
			continue
		}
		if entry.Kind != yaml.MappingNode {
			return nil, errors.New("applications entries must be app names or definitions")
		}
		var app types.CrossPlatformApp
		if err := entry.Decode(&app); err != nil {
			return nil, fmt.Errorf("invalid application definition: %w", err)
		}
		// Validate wants an option for this computer too: give the checked copy
		// one that matches everywhere, so only the definition itself can fail.
		// Its id is longer than, and so different from, every other one.
		checked := app
		if len(app.Install) > 0 {
			id := "any-computer"
			for _, option := range app.Install {
				id += option.OptionID()
			}
			checked.Install = append(slices.Clone(app.Install), types.InstallOption{ID: id, Provider: "script"})
		}
		if err := checked.Validate(); err != nil {
			return nil, fmt.Errorf("invalid application %q: %w", app.Name, err)
		}
		same := func(other types.CrossPlatformApp) bool {
			return normalizeInstallLookup(other.Name) == normalizeInstallLookup(app.Name)
		}
		if i := slices.IndexFunc(known, same); i >= 0 {
			known[i] = app
		} else {
			known = append(known, app)
		}
	}
	if _, err := findApplications(known, names, image); err != nil {
		return nil, err
	}
	settings.ApplicationOverrides = known
	if err := config.RequireValidConfig(ctx, settings); err != nil {
		return nil, err
	}
	return known, nil
}

// findApplications looks names up by application name, then by Linux install
// command, then by kebab-case name (claude-code). Among several matches the
// first that Generate includes for image wins. Each application is returned once.
func findApplications(known []types.CrossPlatformApp, names []string, image string) ([]types.CrossPlatformApp, error) {
	matchers := []func(app types.CrossPlatformApp, name string) bool{
		func(app types.CrossPlatformApp, name string) bool {
			return normalizeInstallLookup(app.Name) == normalizeInstallLookup(name)
		},
		func(app types.CrossPlatformApp, name string) bool {
			return slices.ContainsFunc(app.Install, func(option types.InstallOption) bool {
				command := option.InstallCommand()
				return command != "" && option.AppliesToOS("linux") && normalizeInstallLookup(command) == normalizeInstallLookup(name)
			})
		},
		func(app types.CrossPlatformApp, name string) bool {
			slug := types.AppSlug(name)
			return slug != "" && types.AppSlug(app.Name) == slug
		},
	}
	included := func(app types.CrossPlatformApp) bool {
		app, err := preferContainerOption(app, image)
		if err != nil {
			return false
		}
		result, err := devcontainer.Generate([]types.CrossPlatformApp{app}, devcontainer.Options{Image: image})
		return err == nil && len(result.Included) > 0
	}
	find := func(name string) int {
		for _, matches := range matchers {
			first := -1
			for i, app := range known {
				if !matches(app, name) {
					continue
				}
				if included(app) {
					return i
				}
				if first < 0 {
					first = i
				}
			}
			if first >= 0 {
				return first
			}
		}
		return -1
	}
	var found []types.CrossPlatformApp
	var unknown []string
	seen := map[int]bool{}
	for _, name := range names {
		i := find(name)
		switch {
		case i < 0:
			unknown = append(unknown, name)
		case !seen[i]:
			seen[i] = true
			found = append(found, known[i])
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("applications not found: %s", strings.Join(unknown, ", "))
	}
	return found, nil
}

// containerOptions returns the install options of app that image can use. An
// image whose distribution is unknown can use those that work on both Debian
// and Ubuntu, as in devcontainer.Generate.
func containerOptions(app types.CrossPlatformApp, image string) []types.InstallOption {
	target := devcontainer.ImagePlatform(image)
	if target.Distribution != "" {
		return app.SelectableOptionsForHost("linux", target)
	}
	debian, ubuntu := target, target
	debian.Distribution, ubuntu.Distribution = "debian", "ubuntu"
	app.Install = slices.DeleteFunc(slices.Clone(app.Install), func(option types.InstallOption) bool {
		return !option.MatchesHost("linux", debian) || !option.MatchesHost("linux", ubuntu)
	})
	return app.SelectableOptionsForHost("linux", debian)
}

// preferContainerOption applies the user's `channels:` and `stack:` config to
// app, choosing among the options the image can use. A preference for an
// option the image cannot use is ignored; a channel app does not have on any
// platform is an error.
func preferContainerOption(app types.CrossPlatformApp, image string) (types.CrossPlatformApp, error) {
	prefs := channels.PreferencesFromViper()
	// Without platforms, options are not matched to this computer.
	resolve := func(options []types.InstallOption) (types.CrossPlatformApp, error) {
		candidate := app
		candidate.Install = slices.Clone(options)
		for i := range candidate.Install {
			candidate.Install[i].Platforms = nil
		}
		chosen, _, err := channels.ResolveForInstall(candidate, prefs, "")
		return chosen, err
	}
	if _, err := resolve(app.Install); err != nil {
		return types.CrossPlatformApp{}, err
	}
	if chosen, err := resolve(containerOptions(app, image)); err == nil {
		app.SelectedOptionID = chosen.SelectedOptionID
	}
	return app, nil
}

// devcontainerFile is one generated file and its contents.
type devcontainerFile struct {
	path string
	data []byte
}

// devcontainerRename installs staged files; tests replace it to inject failures.
var devcontainerRename = os.Rename

// writeDevcontainer installs the files as a set. Every destination is checked
// before anything is written, the contents are staged in exclusively created,
// randomly named temporary files, and if installing any file fails the files
// already installed are rolled back, so a failed run leaves an existing
// configuration as it was. Existing files are only replaced with force.
func writeDevcontainer(target string, files []devcontainerFile, force bool) (err error) {
	if info, statErr := os.Lstat(target); statErr == nil && !info.IsDir() {
		return fmt.Errorf("%s exists and is not a directory; move it aside or choose another --dir", target)
	}
	for _, file := range files {
		info, statErr := os.Lstat(file.path)
		switch {
		case errors.Is(statErr, os.ErrNotExist):
		case statErr != nil:
			return fmt.Errorf("checking %s: %w", file.path, statErr)
		case !info.Mode().IsRegular():
			return fmt.Errorf("%s is not a regular file; remove it and run the command again", file.path)
		case !force:
			return fmt.Errorf("%s already exists; use --force to replace it", file.path)
		}
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", target, err)
	}

	staged := make([]string, 0, len(files))
	defer func() {
		for _, path := range staged {
			_ = os.Remove(path) // already renamed into place on success
		}
	}()
	for _, file := range files {
		tmp, stageErr := stageDevcontainerFile(target, file)
		if stageErr != nil {
			return stageErr
		}
		staged = append(staged, tmp)
	}

	// Install each file, moving any original aside first so it can be restored.
	type installed struct{ path, backup string }
	var done []installed
	defer func() {
		for i := len(done) - 1; i >= 0; i-- {
			step := done[i]
			switch {
			case err == nil:
				if step.backup != "" {
					_ = os.Remove(step.backup)
				}
			case step.backup == "":
				_ = os.Remove(step.path)
			default:
				if restoreErr := devcontainerRename(step.backup, step.path); restoreErr != nil {
					err = fmt.Errorf("%w; restoring %s also failed, the original is at %s: %w", err, step.path, step.backup, restoreErr)
				}
			}
		}
	}()
	for i, file := range files {
		step := installed{path: file.path}
		if _, statErr := os.Lstat(file.path); statErr == nil {
			backup, reserveErr := reserveTemp(target, filepath.Base(file.path)+".devex-backup-*")
			if reserveErr != nil {
				return reserveErr
			}
			if renameErr := devcontainerRename(file.path, backup); renameErr != nil {
				_ = os.Remove(backup)
				return fmt.Errorf("backing up %s: %w", file.path, renameErr)
			}
			step.backup = backup
		}
		if renameErr := devcontainerRename(staged[i], file.path); renameErr != nil {
			// Roll this file back together with the ones already installed.
			if step.backup != "" {
				done = append(done, step)
			}
			return fmt.Errorf("writing %s: %w; no files were changed", file.path, renameErr)
		}
		done = append(done, step)
	}
	return nil
}

// stageDevcontainerFile writes data to a new, exclusively created temporary
// file next to the destination and returns its path.
func stageDevcontainerFile(dir string, file devcontainerFile) (path string, err error) {
	tmp, err := os.CreateTemp(dir, filepath.Base(file.path)+".devex-*.tmp")
	if err != nil {
		return "", fmt.Errorf("staging %s: %w", file.path, err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(file.data); err != nil {
		return "", fmt.Errorf("staging %s: %w", file.path, err)
	}
	if err = tmp.Chmod(0o644); err != nil {
		return "", fmt.Errorf("staging %s: %w", file.path, err)
	}
	if err = tmp.Close(); err != nil {
		return "", fmt.Errorf("staging %s: %w", file.path, err)
	}
	return tmp.Name(), nil
}

// reserveTemp creates an empty, exclusively owned temporary file name in dir.
func reserveTemp(dir, pattern string) (string, error) {
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", fmt.Errorf("reserving a backup name in %s: %w", dir, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("reserving a backup name in %s: %w", dir, err)
	}
	return tmp.Name(), nil
}
