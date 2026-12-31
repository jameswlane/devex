package vcshost

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Undo contains no command line, credential or key material. The digest binds
// restoration to the exact state this run left on the account or in Git.
type Undo struct {
	Service  Service  `json:"service"`
	Host     string   `json:"host"`
	KeyID    int64    `json:"key_id,omitempty"`
	Previous []string `json:"previous,omitempty"`
	Digest   string   `json:"digest"`
}

func digest(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func helperKey(host string) string { return "credential.https://" + host + ".helper" }

func helpers(ctx context.Context, host string) ([]string, error) {
	data, err := exec.CommandContext(ctx, "git", "config", "--global", "--null", "--get-all", helperKey(host)).Output()
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("read Git credential helpers for %s: %w", host, err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"), nil
}

// Never copy arbitrary helper scripts or arguments into history. They can
// embed secrets and could turn edited history into executable shell code.
func safeHelpers(values []string) bool {
	for _, value := range values {
		switch value {
		case "", "store", "cache", "osxkeychain", "manager", "manager-core", "libsecret", "wincred", "!glab auth git-credential", "!gh auth git-credential":
		default:
			return false
		}
	}
	return true
}

// ownHelper reports whether values is the helper chain this host's CLI
// writes for itself, with or without the leading reset entry.
func (h account) ownHelper(values []string) bool {
	var helper string
	switch {
	case len(values) == 1:
		helper = values[0]
	case len(values) == 2 && values[0] == "":
		helper = values[1]
	default:
		return false
	}
	path, err := exec.LookPath(h.service.binary())
	if err != nil {
		return false
	}
	candidates := []string{path, h.service.binary()}
	// The CLIs write os.Executable(), which resolves symlinks on Linux.
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
		candidates = append(candidates, resolved)
	}
	for _, exe := range candidates {
		// gh wraps a path that contains a space, $ or backslash in single
		// quotes, without escaping it.
		for _, written := range []string{exe, "'" + exe + "'"} {
			if helper == "!"+written+" auth git-credential" {
				return true
			}
		}
	}
	return false
}

// Login may configure Git itself. Snapshot around both commands, including
// failed commands that wrote only part of the helper chain.
func (h account) withHelpers(ctx context.Context, report *Report, run func() error) error {
	hosts := []string{h.host}
	if h.service == GitHub && h.host == "github.com" {
		hosts = append(hosts, "gist.github.com")
	}
	before := map[string][]string{}
	for _, host := range hosts {
		values, err := helpers(ctx, host)
		if err != nil {
			return err
		}
		if !safeHelpers(values) && !h.ownHelper(values) {
			return fmt.Errorf("refusing to overwrite a custom credential helper for %s that cannot be safely recorded for undo", host)
		}
		before[host] = values
	}
	runErr := run()
	// Snapshot even after cancellation, so a helper the run changed keeps
	// its undo record.
	snapshot, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	for _, host := range hosts {
		after, err := helpers(snapshot, host)
		if err != nil {
			runErr = errors.Join(runErr, err)
			continue
		}
		if slices.Equal(before[host], after) {
			continue
		}
		report.Changes = append(report.Changes, "Configured Git credentials for "+host)
		if safeHelpers(before[host]) {
			report.Undo = append(report.Undo, Undo{Service: h.service, Host: host, Previous: before[host], Digest: digest(after)})
		} else {
			report.Changes = append(report.Changes, "Previous custom helper for "+host+" cannot be restored automatically")
		}
	}
	return runErr
}

// writeHelpers replaces the host's whole helper chain in one step. Git
// writes one value per command, so a lock taken by another writer between
// commands would leave part of a chain. Instead it holds Git's own lock on
// the global config file, edits a copy, and renames the copy into place, so
// the chain is either fully written or left as it was. expect is the chain
// the caller read; it must still be current once the lock is held.
func writeHelpers(ctx context.Context, host string, expect, values []string) error {
	key := helperKey(host)
	path, err := globalConfig()
	if err != nil {
		return fmt.Errorf("write credential helper for %s: %w", host, err)
	}
	if !filepath.IsAbs(path) {
		// Git resolves a relative GIT_CONFIG_GLOBAL from the repository
		// root, so let Git write it, one value per command.
		return writeEach(ctx, key, values)
	}
	// Git locks and replaces the target of a symlinked config file.
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	} else if info, lerr := os.Lstat(path); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("write credential helper for %s: resolve %s: %w", host, path, err)
	}
	check := func() error {
		now, err := helpers(ctx, host)
		if err != nil {
			return err
		}
		if !slices.Equal(now, expect) {
			return fmt.Errorf("credential helper for %s changed while writing; leaving it intact", host)
		}
		return nil
	}
	if err := replaceConfig(ctx, path, key, values, check); err != nil {
		return fmt.Errorf("write credential helper for %s: %w", host, err)
	}
	return nil
}

func writeEach(ctx context.Context, key string, values []string) error {
	if len(values) == 0 {
		return exec.CommandContext(ctx, "git", "config", "--global", "--unset-all", key).Run()
	}
	for i, value := range values {
		op := "--add"
		if i == 0 {
			op = "--replace-all"
		}
		if err := exec.CommandContext(ctx, "git", "config", "--global", op, key, value).Run(); err != nil {
			return fmt.Errorf("write %s: %w", key, err)
		}
	}
	return nil
}

func readable(path string) bool {
	f, err := os.Open(path) // #nosec G703 -- only checks that the file can be opened
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// globalConfig is the file `git config --global` writes to.
func globalConfig() (string, error) {
	if path, ok := os.LookupEnv("GIT_CONFIG_GLOBAL"); ok {
		if path == "" {
			return "", errors.New("GIT_CONFIG_GLOBAL is empty")
		}
		return path, nil
	}
	home := os.Getenv("HOME")
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return "", err
		}
	}
	user := filepath.Join(home, ".gitconfig")
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(home, ".config")
	}
	xdg = filepath.Join(xdg, "git", "config")
	if !readable(user) && readable(xdg) {
		return xdg, nil
	}
	return user, nil
}

func replaceConfig(ctx context.Context, path, key string, values []string, check func() error) (err error) {
	mode, existing := os.FileMode(0o666), false
	if info, statErr := os.Stat(path); statErr == nil {
		mode, existing = info.Mode().Perm(), true
	}
	// The same lock file Git takes, so no Git command writes the file
	// until the copy replaces it.
	lockPath := path + ".lock"
	lock, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}
	defer func() {
		if lock != nil {
			_ = lock.Close()
			_ = os.Remove(lockPath)
		}
	}()
	// The umask must not narrow an existing file's mode.
	if existing {
		if err := lock.Chmod(mode); err != nil {
			return err
		}
	}
	if err := check(); err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp("", "devex-gitconfig-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	var edits [][]string
	if len(values) == 0 {
		edits = append(edits, []string{"--unset-all", key})
	}
	for i, value := range values {
		op := "--add"
		if i == 0 {
			op = "--replace-all"
		}
		edits = append(edits, []string{op, key, value})
	}
	for _, edit := range edits {
		args := append([]string{"config", "--file", tmpPath}, edit...)
		if out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if data, err = os.ReadFile(tmpPath); err != nil {
		return err
	}
	if _, err := lock.Write(data); err != nil {
		return err
	}
	if err := lock.Sync(); err != nil {
		return err
	}
	if err := lock.Close(); err != nil {
		lock = nil
		_ = os.Remove(lockPath)
		return err
	}
	lock = nil
	if err := os.Rename(lockPath, path); err != nil {
		_ = os.Remove(lockPath)
		return err
	}
	return nil
}

func (h account) setupGit(ctx context.Context) error {
	if h.service == GitHub {
		if err := h.command(ctx, "auth", "setup-git", "--hostname", h.host).Run(); err != nil {
			return fmt.Errorf("gh auth setup-git failed for %s: %w", h.host, err)
		}
		return nil
	}
	// glab's --setup-git-credential-helper is a login flag. Configure the
	// same host-specific chain for existing sessions without another login.
	// Always lead with the reset entry, so an inherited credential.helper
	// such as store cannot answer before glab, and keep the executable path
	// glab's own login just wrote.
	current, err := helpers(ctx, h.host)
	if err != nil {
		return err
	}
	helper := "!glab auth git-credential"
	if h.ownHelper(current) {
		if len(current) == 2 {
			return nil
		}
		helper = current[0]
	}
	return writeHelpers(ctx, h.host, current, []string{"", helper})
}

func (u Undo) Valid() bool {
	return (u.Service == GitHub || u.Service == GitLab) && validHost(u.Host) && u.KeyID >= 0 && len(u.Digest) == 64 && safeHelpers(u.Previous)
}

func (s Service) restore(ctx context.Context, u Undo) error {
	if !u.Valid() || u.Service != s {
		return errors.New("invalid vcs-host undo record")
	}
	if u.KeyID != 0 {
		return (account{service: s, host: u.Host}).removeKey(ctx, u)
	}
	current, err := helpers(ctx, u.Host)
	if err != nil || slices.Equal(current, u.Previous) {
		return err
	}
	// GitLab setup-git may lead the chain login wrote with a reset entry.
	if digest(current) != u.Digest && (len(current) < 2 || current[0] != "" || digest(current[1:]) != u.Digest) {
		return fmt.Errorf("credential helper for %s changed since setup; leaving it intact", u.Host)
	}
	return writeHelpers(ctx, u.Host, current, u.Previous)
}
