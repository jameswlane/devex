package trybox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	// runWrapperPath is a root-owned script inside the container that runs
	// commands under `env -i` with the configured environment so environment
	// values do not appear in the host's process list.
	runWrapperPath = "/usr/local/lib/devex-try-exec"

	defaultContainerPATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	defaultContainerLANG = "C.UTF-8"
)

func prepareContainer(ctx context.Context, e *Engine, cfg *engineConfig, container string, opts Options) error {
	writeProgress(opts.Progress, fmt.Sprintf("Preparing %s container...", opts.Image.Name))

	if err := installBasePackages(ctx, e, cfg, container, opts); err != nil {
		return err
	}
	if err := setupContainerUser(ctx, e, cfg, container, opts.Image.Distribution, buildProxyExportPrefix(opts.Env), opts.Log); err != nil {
		return err
	}
	if slices.Contains(opts.Image.Packages, "sudo") {
		if err := verifyContainerSudo(ctx, e, cfg, container, opts.Log); err != nil {
			return err
		}
	}
	return nil
}

func installBasePackages(ctx context.Context, e *Engine, cfg *engineConfig, container string, opts Options) error {
	pkgs := opts.Image.Packages
	if len(pkgs) == 0 {
		return nil
	}

	proxyPrefix := buildProxyExportPrefix(opts.Env)
	quotedPkgs := joinShellWords(pkgs)

	var script string
	switch opts.Image.Distribution {
	case "ubuntu", "debian":
		script = fmt.Sprintf(
			"set -eu\n%s"+
				"printf '%%s' %s > /etc/apt/apt.conf.d/80-devex-e2e-retries\n"+
				"DEBIAN_FRONTEND=noninteractive apt-get update\n"+
				"DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends %s\n"+
				"rm -rf /var/lib/apt/lists/*\n",
			proxyPrefix,
			shellQuote(aptRetriesConfig),
			quotedPkgs,
		)
	case "fedora", "centos":
		script = fmt.Sprintf(
			"set -eu\n%s"+
				"dnf install -y --allowerasing %s\n"+
				"dnf clean packages\n",
			proxyPrefix,
			quotedPkgs,
		)
	case "opensuse-leap", "opensuse-tumbleweed":
		if err := runRootScriptWithArgs(ctx, e, cfg, container, proxyPrefix+zypperSetupScript, pkgs, opts.Log); err != nil {
			return fmt.Errorf("install base packages on %s: %w", opts.Image.Name, err)
		}
		if err := runRootScript(ctx, e, cfg, container, "set -eu\nzypper clean\n", opts.Log); err != nil {
			return fmt.Errorf("clean zypper cache on %s: %w", opts.Image.Name, err)
		}
		return nil
	case "arch":
		script = fmt.Sprintf(
			"set -eu\n%s"+
				"pacman -Syu --noconfirm --needed %s\n"+
				"pacman -Scc --noconfirm\n"+
				// Arch's tmpfiles provision.conf creates an empty SSH directory.
				// Refuse to proceed if anything is in it.
				"if [ -d /root/.ssh ]; then rmdir /root/.ssh; fi\n",
			proxyPrefix,
			quotedPkgs,
		)
	default:
		return fmt.Errorf("no package installer configured for distribution %q", opts.Image.Distribution)
	}

	if err := runRootScript(ctx, e, cfg, container, script, opts.Log); err != nil {
		return fmt.Errorf("install base packages on %s: %w", opts.Image.Name, err)
	}
	return nil
}

func setupContainerUser(ctx context.Context, e *Engine, cfg *engineConfig, container, distribution, proxyPrefix string, logOut io.Writer) error {
	sudoersContent := User + " ALL=(ALL) NOPASSWD:ALL\n"
	if distribution == "fedora" || distribution == "centos" {
		// On Ubuntu hosts with rootless Podman, the host's unix-chkpwd AppArmor
		// profile also applies inside the container and denies PAM account checks.
		// Apply only on dnf distros so Ubuntu 26.04's sudo-rs is not given this option.
		sudoersContent = fmt.Sprintf("Defaults:%s !pam_acct_mgmt\n%s", User, sudoersContent)
	}
	if proxyPrefix != "" {
		// sudo drops the proxy, and package managers can't download without it.
		sudoersContent = "Defaults env_keep += \"" + strings.Join(proxyKeys, " ") + "\"\n" + sudoersContent
	}
	script := fmt.Sprintf(`set -eu
if id -u ubuntu >/dev/null 2>&1; then
	userdel --remove ubuntu
fi
useradd --no-create-home --home-dir %[1]s --shell /bin/bash --uid 1000 %[2]s
grp=$(id -gn %[2]s)
install -d -o %[2]s -g "$grp" -m 0755 %[1]s
mkdir -p /etc/sudoers.d
printf '%%s' %[3]s > /etc/sudoers.d/%[2]s
chmod 0440 /etc/sudoers.d/%[2]s
install -d -o root -g root -m 0755 %[4]s
install -d -o %[2]s -g "$grp" -m 0755 %[5]s
`, shellQuote(Home), shellQuote(User), shellQuote(sudoersContent), shellQuote(Dir), shellQuote(OutDir))

	if err := runRootScript(ctx, e, cfg, container, script, logOut); err != nil {
		return fmt.Errorf("prepare user %s in container: %w", User, err)
	}
	return nil
}

func verifyContainerSudo(ctx context.Context, e *Engine, cfg *engineConfig, container string, logOut io.Writer) error {
	var errBuf bytes.Buffer
	stderr := combineWriters(logOut, &errBuf)
	args := []string{"exec", "-u", User, "-w", Home, container, "sudo", "-n", "true"}
	_, err := e.deps.runner.Run(ctx, e.isolatedStreamSpec(cfg, args, nil, logOut, stderr))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("passwordless sudo check for %s failed inside container: %s", User, explainCommandError(errBuf.String(), err))
	}
	return nil
}

type stagedFile struct {
	cleanPath string
	source    string
	data      []byte
	size      int64
	mode      os.FileMode
	owned     bool
}

func validateAndStageFiles(files []File, env map[string]string) ([]stagedFile, error) {
	wrapperScript, err := buildRunWrapperScript(env)
	if err != nil {
		return nil, err
	}

	staged := make([]stagedFile, 0, len(files)+1)
	staged = append(staged, stagedFile{
		cleanPath: runWrapperPath,
		data:      []byte(wrapperScript),
		size:      int64(len(wrapperScript)),
		mode:      0o755,
		owned:     false,
	})

	for _, f := range files {
		cleanPath, err := validateContainerPath(f.Path)
		if err != nil {
			return nil, err
		}
		if cleanPath == runWrapperPath || cleanPath == Dir || cleanPath == OutDir {
			return nil, fmt.Errorf("file path %q collides with a reserved container path", f.Path)
		}
		mode := f.Mode.Perm()
		var size int64
		if f.Source != "" {
			info, statErr := os.Stat(f.Source)
			if statErr != nil {
				return nil, fmt.Errorf("read file %s for container path %s: %w", f.Source, cleanPath, statErr)
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("source %s for container path %s is not a regular file", f.Source, cleanPath)
			}
			size = info.Size()
			if mode == 0 {
				mode = info.Mode().Perm()
			}
		} else {
			size = int64(len(f.Data))
		}
		if mode == 0 {
			mode = 0o644
		}
		staged = append(staged, stagedFile{
			cleanPath: cleanPath,
			source:    f.Source,
			data:      f.Data,
			size:      size,
			mode:      mode,
			owned:     f.Owned,
		})
	}
	return staged, nil
}

func validateContainerPath(p string) (string, error) {
	if p == "" || !strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("container file path %q must be a clean absolute path", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("container file path %q must not contain '..'", p)
		}
	}
	clean := path.Clean(p)
	if clean == "/" || !strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("container file path %q must name a file", p)
	}
	return clean, nil
}

func copyFiles(ctx context.Context, e *Engine, cfg *engineConfig, container string, staged []stagedFile, opts Options) error {
	if len(opts.Files) > 0 {
		writeProgress(opts.Progress, "Copying files into container...")
	}

	if err := runRootScript(ctx, e, cfg, container, buildPreCopyDirsScript(staged), opts.Log); err != nil {
		return fmt.Errorf("prepare directories in container: %w", err)
	}
	if err := streamTarToContainer(ctx, e, cfg, container, staged, opts.Log); err != nil {
		return fmt.Errorf("copy files into container: %w", err)
	}
	if err := runRootScript(ctx, e, cfg, container, buildPostCopyChownScript(staged), opts.Log); err != nil {
		return fmt.Errorf("set file ownership and permissions in container: %w", err)
	}
	return nil
}

func buildPreCopyDirsScript(staged []stagedFile) string {
	var b strings.Builder
	b.WriteString("set -eu\n")
	fmt.Fprintf(&b, "grp=$(id -gn %s)\n", shellQuote(User))
	for _, f := range staged {
		dir := path.Dir(f.cleanPath)
		if dir == "/" || dir == "." {
			continue
		}
		if !f.owned {
			fmt.Fprintf(&b, "mkdir -p -- %s\n", shellQuote(dir))
			continue
		}
		// Walk ancestors top-down so only newly created folders are given to User;
		// pre-existing system directories and Dir remain untouched.
		for _, anc := range ancestorDirs(dir) {
			q := shellQuote(anc)
			fmt.Fprintf(&b, "if [ ! -d %s ]; then mkdir -m 0755 -- %s && chown %s:\"$grp\" -- %s; fi\n", q, q, shellQuote(User), q)
		}
	}
	return b.String()
}

func ancestorDirs(dir string) []string {
	parts := strings.Split(strings.TrimPrefix(path.Clean(dir), "/"), "/")
	out := make([]string, 0, len(parts))
	cur := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		cur += "/" + p
		out = append(out, cur)
	}
	return out
}

func buildPostCopyChownScript(staged []stagedFile) string {
	var b strings.Builder
	b.WriteString("set -eu\n")
	fmt.Fprintf(&b, "grp=$(id -gn %s)\n", shellQuote(User))
	for _, f := range staged {
		q := shellQuote(f.cleanPath)
		if f.owned {
			fmt.Fprintf(&b, "chown %s:\"$grp\" -- %s\n", shellQuote(User), q)
		} else {
			fmt.Fprintf(&b, "chown 0:0 -- %s\n", q)
		}
		fmt.Fprintf(&b, "chmod %04o -- %s\n", f.mode.Perm(), q)
	}
	return b.String()
}

func streamTarToContainer(ctx context.Context, e *Engine, cfg *engineConfig, container string, staged []stagedFile, logOut io.Writer) error {
	pr, pw := io.Pipe()
	writeErrCh := make(chan error, 1)
	go func() {
		err := writeTarArchive(pw, staged)
		_ = pw.CloseWithError(err)
		writeErrCh <- err
	}()

	var errBuf bytes.Buffer
	stderr := combineWriters(logOut, &errBuf)
	_, runErr := e.deps.runner.Run(ctx, e.isolatedStreamSpec(cfg, []string{"cp", "-", container + ":/"}, pr, logOut, stderr))
	_ = pr.Close()
	writeErr := <-writeErrCh

	if ctx.Err() != nil {
		return ctx.Err()
	}
	if writeErr != nil && !errors.Is(writeErr, io.ErrClosedPipe) {
		return writeErr
	}
	if runErr != nil {
		return fmt.Errorf("%s", explainEngineError(e.Name(), errBuf.String(), runErr))
	}
	return nil
}

func writeTarArchive(w io.Writer, staged []stagedFile) error {
	tw := tar.NewWriter(w)
	for _, f := range staged {
		hdr := &tar.Header{
			Name: strings.TrimPrefix(f.cleanPath, "/"),
			Mode: int64(f.mode.Perm()),
			Size: f.size,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if f.source != "" {
			src, err := os.Open(f.source)
			if err != nil {
				return err
			}
			_, copyErr := io.CopyN(tw, src, f.size)
			closeErr := src.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		} else if len(f.data) > 0 {
			if _, err := tw.Write(f.data); err != nil {
				return err
			}
		}
	}
	return tw.Close()
}

func buildRunWrapperScript(userEnv map[string]string) (string, error) {
	merged := map[string]string{
		"PATH": defaultContainerPATH,
		"HOME": Home,
		"USER": User,
		"LANG": defaultContainerLANG,
	}
	for k, v := range userEnv {
		if err := validateEnvEntry(k, v); err != nil {
			return "", err
		}
		merged[k] = v
	}

	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var b strings.Builder
	b.WriteString("#!/bin/sh\nexec env -i")
	for _, k := range keys {
		b.WriteByte(' ')
		b.WriteString(shellQuote(k + "=" + merged[k]))
	}
	b.WriteString(" \"$@\"\n")
	return b.String(), nil
}

func validateEnvEntry(key, value string) error {
	if key == "" || strings.ContainsAny(key, "=\x00") {
		return fmt.Errorf("invalid environment variable name %q", key)
	}
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("environment variable %q contains a NUL byte", key)
	}
	return nil
}

var proxyKeys = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"}

func buildProxyExportPrefix(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	var b strings.Builder
	for _, k := range proxyKeys {
		if v, ok := env[k]; ok && v != "" {
			fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(v))
		}
	}
	return b.String()
}

func runRootScript(ctx context.Context, e *Engine, cfg *engineConfig, container, script string, logOut io.Writer) error {
	return runRootScriptWithArgs(ctx, e, cfg, container, script, nil, logOut)
}

func runRootScriptWithArgs(ctx context.Context, e *Engine, cfg *engineConfig, container, script string, scriptArgs []string, logOut io.Writer) error {
	args := make([]string, 0, len(scriptArgs)+6)
	args = append(args, "exec", "-i", "-u", "0", container, "sh", "-s")
	if len(scriptArgs) > 0 {
		args = append(args, "--")
		args = append(args, scriptArgs...)
	}
	var errBuf bytes.Buffer
	stderr := combineWriters(logOut, &errBuf)
	_, err := e.deps.runner.Run(ctx, e.isolatedStreamSpec(cfg, args, strings.NewReader(script), logOut, stderr))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s", explainCommandError(errBuf.String(), err))
	}
	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func joinShellWords(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = shellQuote(w)
	}
	return strings.Join(quoted, " ")
}

func combineWriters(a, b io.Writer) io.Writer {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	default:
		return io.MultiWriter(a, b)
	}
}

func writeProgress(w io.Writer, msg string) {
	if w == nil {
		return
	}
	_, _ = fmt.Fprintln(w, msg)
}
