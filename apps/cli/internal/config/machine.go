package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// MachinesDirectory is the folder in the user's configuration that holds one
// folder for each machine.
const MachinesDirectory = "machines"

// readHostName reads this machine's host name once: it can't change the
// configuration halfway through a command.
var readHostName = sync.OnceValues(systemHostName)

func systemHostName() (string, error) {
	if runtime.GOOS != "darwin" {
		return os.Hostname()
	}
	// The network can set what hostname prints on macOS. The local host name is
	// the one in System Settings, and stays the same everywhere.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--get", "LocalHostName").Output()
	if err != nil {
		return "", fmt.Errorf("read the local host name with scutil: %w", err)
	}
	return string(output), nil
}

// MachineName returns the name of the machines/ folder for this machine: its
// host name in lowercase, up to the first dot.
func MachineName() (string, error) {
	host, err := readHostName()
	if err != nil {
		return "", fmt.Errorf("find the name of this machine: %w", err)
	}
	return shortHostName(host)
}

func shortHostName(host string) (string, error) {
	name, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(host)), ".")
	if name == "" || strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("the host name %q can't be the name of a folder in %s", host, MachinesDirectory)
	}
	return name, nil
}

// Machine says which folder in machines/ is for this machine.
type Machine struct {
	// Name is the folder name DevEx looks for, in lowercase, or "" with NameErr.
	Name    string
	NameErr error
	// Dir is the folder for this machine, or where it would be.
	Dir   string
	Found bool
	// Others are the names of the folders for other machines, sorted.
	Others []string
	// Err says why DevEx can't tell which folder to use. The configuration
	// doesn't load with it.
	Err error
}

// Machine looks up this machine's folder in the user's configuration.
func (s *CrossPlatformSettings) Machine() Machine {
	return MachineIn(s.GetUserConfigDir())
}

// MachineIn is CrossPlatformSettings.Machine for the user configuration in
// userDir.
func MachineIn(userDir string) Machine {
	var machine Machine
	machine.Name, machine.NameErr = MachineName()
	root := filepath.Join(userDir, MachinesDirectory)
	if machine.NameErr == nil {
		machine.Dir = filepath.Join(root, machine.Name)
	}
	folders, err := MachineFolders(userDir)
	if err != nil {
		machine.Err = err
		return machine
	}
	var own []string
	for _, folder := range folders {
		if machine.NameErr == nil && strings.EqualFold(folder, machine.Name) {
			own = append(own, folder)
		} else {
			machine.Others = append(machine.Others, folder)
		}
	}
	switch {
	case machine.NameErr != nil && len(folders) > 0:
		machine.Err = fmt.Errorf("can't tell which folder in %s is for this machine: %w", root, machine.NameErr)
	case len(own) > 1:
		machine.Err = fmt.Errorf("%s in %s are all for this machine, %s: keep one", strings.Join(own, ", "), root, machine.Name)
	}
	if len(own) > 0 {
		machine.Dir = filepath.Join(root, own[0])
		machine.Found = true
		if _, err := os.Stat(machine.Dir); err != nil && machine.Err == nil {
			machine.Err = fmt.Errorf("read the folder for this machine: %w", err)
		}
	}
	return machine
}

// MachineFolders lists the folders in machines/ of the user configuration in
// userDir, sorted. Hidden folders and files are not for a machine.
func MachineFolders(userDir string) ([]string, error) {
	root := filepath.Join(userDir, MachinesDirectory)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		// Windows says the same about a file.
		if _, statErr := os.Stat(root); statErr != nil {
			return nil, nil //nolint:nilerr // there is no machines/
		}
		err = fmt.Errorf("%s is not a folder", root)
	}
	if err != nil {
		return nil, fmt.Errorf("list the folders for machines: %w", err)
	}
	var folders []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		// The folder can be a link, for example into a dotfiles repository.
		// One that leads nowhere counts: only the machine it is for must fail.
		info, err := os.Stat(filepath.Join(root, entry.Name()))
		if err != nil || info.IsDir() {
			folders = append(folders, entry.Name())
		}
	}
	return folders, nil
}

// SplitMachinePath splits a slash-separated path in the user's configuration,
// machines/<folder>/<rest>. ok is false for every other path.
func SplitMachinePath(path string) (folder, rest string, ok bool) {
	parts := strings.SplitN(path, "/", 3)
	if len(parts) < 3 || parts[0] != MachinesDirectory || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// UserConfigurationFiles is ConfigurationFiles for the user tier: it also lists
// the files in the folder of every machine.
func UserConfigurationFiles(dir string) ([]string, error) {
	files, err := ConfigurationFiles(dir)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(dir, MachinesDirectory)
	folders, err := MachineFolders(dir)
	if err != nil {
		return nil, err
	}
	for _, path := range append([]string{root}, joinAll(root, folders)...) {
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("list configuration in %s: configuration path %s is a symbolic link", dir, path)
		}
	}
	for _, folder := range folders {
		machineFiles, err := ConfigurationFiles(filepath.Join(root, folder))
		if err != nil {
			return nil, err
		}
		for _, file := range machineFiles {
			files = append(files, MachinesDirectory+"/"+folder+"/"+file)
		}
	}
	slices.Sort(files)
	return files, nil
}

func joinAll(dir string, names []string) []string {
	paths := make([]string, 0, len(names))
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths
}

// checkMachineFolders adds what is wrong with the folders of other machines in
// the user's configuration, and with machines/ itself. The settings for this
// machine don't come from them, so this is only for a command that validates.
// result has what validating the tiers of this machine found.
func checkMachineFolders(ctx context.Context, settings CrossPlatformSettings, listed ListedApplications, catalogApps []types.CrossPlatformApp, strict bool, result *ValidationResult) error {
	tiers := ConfigTiers(settings)
	userDir := settings.GetUserConfigDir()
	var shared []string // the tiers that every machine has
	for _, tier := range tiers {
		if tier.Key == TierMachine {
			continue
		}
		shared = append(shared, tier.Dir)
		if misplaced := filepath.Join(tier.Dir, MachinesDirectory); tier.Key != TierUser {
			if info, err := os.Stat(misplaced); err == nil && info.IsDir() {
				result.Add(Diagnostic{
					Severity: SeverityWarning, Category: CategorySchema, File: misplaced,
					Message: fmt.Sprintf("DevEx doesn't read this folder; a machine's folder belongs in %s", filepath.Join(userDir, MachinesDirectory)),
				})
			}
		}
	}
	root := filepath.Join(userDir, MachinesDirectory)
	// MachineIn has reported a folder that can't be listed.
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		if !entry.IsDir() && isYamlFile(entry.Name()) {
			result.Add(Diagnostic{
				Severity: SeverityWarning, Category: CategorySchema, File: filepath.Join(root, entry.Name()),
				Message: "DevEx doesn't read this file; put it in a folder with the name of the machine",
			})
		}
	}
	seen := make(map[Diagnostic]bool, len(result.Diagnostics))
	for _, d := range result.Diagnostics {
		seen[d] = true
	}
	folders := map[string]string{}
	for _, folder := range settings.Machine().Others {
		dir := filepath.Join(root, folder)
		if short, _, dotted := strings.Cut(folder, "."); dotted {
			result.Add(Diagnostic{
				Severity: SeverityWarning, Category: CategorySchema, File: dir,
				Message: fmt.Sprintf("No machine uses this folder: DevEx looks for the host name up to the first dot, as in %q", short),
			})
		}
		if first, ok := folders[strings.ToLower(folder)]; ok {
			result.Add(Diagnostic{
				Severity: SeverityError, Category: CategorySchema, File: dir,
				Message: fmt.Sprintf("%s is a folder for the same machine: keep one", first),
			})
		}
		folders[strings.ToLower(folder)] = folder
		if _, err := os.Stat(dir); err != nil {
			result.Add(Diagnostic{
				Severity: SeverityError, Category: CategorySchema, File: dir,
				Message: fmt.Sprintf("Unable to read configuration directory: %v", err),
			})
			continue
		}
		other, err := validateConfigDirs(ctx, settings, append(slices.Clone(shared), dir), listed, catalogApps, strict)
		if err != nil {
			return err
		}
		for _, d := range other.Diagnostics {
			if seen[d] {
				continue
			}
			seen[d] = true
			if d.File != dir && !strings.HasPrefix(d.File, dir+string(filepath.Separator)) {
				d.Message = fmt.Sprintf("On the machine %s: %s", folder, d.Message)
			}
			result.Add(d)
		}
	}
	return nil
}
