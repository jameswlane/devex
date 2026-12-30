//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	nvimDigest = "7a4adf657f0b775ee4f4de6c94353b4a0548a3c6b31049a20538e05d4eea411a"
	nodeDir    = ".local/share/mise/installs/node/22.14.0/"
	pythonDir  = ".local/share/mise/installs/python/3.12.10/"
	rgDir      = "/opt/e2e-ripgrep"
)

type providerTool struct {
	app, provider, command, path, version string
}

func providerTools() []providerTool {
	tree := "tree v2.2.1"
	if nativeMethod() == "apt" {
		tree = "tree v2.1.1"
	}
	tools := []providerTool{
		{"rt-tree", nativeMethod(), "tree", "/usr/bin/tree", tree},
		{"mise", "curlpipe", "mise", ".local/bin/mise", ""},
		{"Node.js", "mise", "node", nodeDir + "bin/node", "v22.14.0"},
		{"rt-marked", "npm", "marked", nodeDir + "bin/marked", "15.0.7"},
		{"rt-prettier", "npm", "prettier", nodeDir + "bin/prettier", "3.5.3"},
		{"rt-python", "mise", "python", pythonDir + "bin/python", "Python 3.12.10"},
		{"rt-cowsay", "pip", "cowsay", ".local/bin/cowsay", "6.1"},
		{"rt-ripgrep", "curlpipe", "rg", rgDir + "/rg", "ripgrep 14.1.1 (rev 4649aa9700)"},
		{"rt-neovim", "appimage", "nvim", ".local/bin/nvim", "NVIM v0.11.5"},
	}
	if nativeMethod() == "apt" {
		tools = append(tools, providerTool{"fd", "deb", "fd", "/usr/bin/fd", "fd 10.2.0"})
	}
	return tools
}

type providerRun struct {
	home, config, binary string
	sudo                 bool
	env                  map[string]string
	packages             []string
	original             map[string]string
}

var _ = Describe("Multi-provider round trip", Label("destructive", "roundtrip"), func() {
	for _, sudo := range []bool{false, true} {
		It(fmt.Sprintf("installs one configuration (sudo=%t)", sudo), func() {
			if os.Getenv("DEVEX_E2E_DESTRUCTIVE") != "1" {
				Skip("requires DEVEX_E2E_DESTRUCTIVE=1 in a disposable sandbox")
			}
			if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" || !slices.Contains([]string{"ubuntu-24.04", "fedora-44"}, currentDistro()) {
				Skip("the native versions and release artifacts are pinned for ubuntu-24.04 and fedora-44 on linux/amd64")
			}
			r := newProviderRun(sudo)
			r.install()
			r.checkStatus()
			r.repeat()
			if !sudo {
				r.failures()
				r.remove()
			}
		})
	}
})

func newProviderRun(sudo bool) *providerRun {
	GinkgoHelper()
	binary, err := exec.LookPath(sandbox.binary)
	Expect(err).NotTo(HaveOccurred())
	home := sandbox.home
	r := &providerRun{home: home, binary: binary, sudo: sudo, env: map[string]string{"SHELL": "/bin/bash"}, packages: installedPackages(home)}
	saved, err := os.MkdirTemp(sandbox.work, "provider-home-")
	Expect(err).NotTo(HaveOccurred())
	moveDirEntries(home, saved)
	DeferCleanup(func() {
		clearDirWithSudo(home)
		moveDirEntries(saved, home)
		Expect(os.Remove(saved)).To(Succeed())
	})
	Expect(os.CopyFS(home, os.DirFS("/etc/skel"))).To(Succeed())
	// Fedora already provides /usr/bin/python. It cannot satisfy a mise check.
	r.original = map[string]string{}
	for _, t := range providerTools() {
		r.original[t.command] = r.login("type -P " + t.command + " || true")
		Expect(r.original[t.command]).NotTo(Equal(t.file(home)))
	}
	Expect(packageNameSet(r.packages)).NotTo(Or(HaveKey("tree"), HaveKey("dos2unix"), HaveKey("fd")))
	_, pathErr := os.Lstat(rgDir)
	Expect(os.IsNotExist(pathErr)).To(BeTrue(), "unexpected provider destination %s", rgDir)
	DeferCleanup(func() {
		r.asRoot("rm", "-rf", "--", rgDir)
		cleanupRoundtripPackages(home, addedPackageNames(r.packages, installedPackages(home))...)
		Expect(installedPackages(home)).To(Equal(r.packages))
	})
	dir := fixturePath("roundtrip-providers")
	fixture := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		Expect(err).NotTo(HaveOccurred())
		return b
	}
	data := fixture("config.yaml")
	if nativeMethod() == "apt" {
		deb, ok := bytes.CutPrefix(fixture("ubuntu.yaml"), []byte("applications:\n"))
		Expect(ok).To(BeTrue())
		data = append(data, deb...)
	}
	r.config = filepath.Join(sandbox.work, "providers.yaml")
	Expect(os.WriteFile(r.config, data, 0600)).To(Succeed())
	return r
}

func (r *providerRun) asRoot(args ...string) string {
	GinkgoHelper()
	out, err := sandbox.run(r.home, "sudo", time.Minute, nil, args...)
	Expect(err).NotTo(HaveOccurred(), "sudo %v: %s", args, out)
	return out
}

func (r *providerRun) run(args ...string) (string, string, error) {
	cmd := r.binary
	args = append(args, "--config", r.config, "--non-interactive")
	if r.sudo {
		cmd = "sudo"
		args = append([]string{"DEVEX_NONINTERACTIVE=1", "DEVEX_PLUGIN_REGISTRY_URL=" + sandbox.registry, r.binary}, args...)
	}
	return sandbox.runWithStderr(r.home, cmd, packageInstallTimeout, r.env, args...)
}

func (r *providerRun) login(script string) string {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "env", "-i", "HOME="+r.home, "SHELL=/bin/bash", "USER=tester", "LOGNAME=tester", "TERM=dumb", "PATH=/usr/local/bin:/usr/bin:/bin", "/bin/bash", "-il")
	// mise activates at the prompt, so feed commands over stdin.
	cmd.Dir = r.home
	cmd.Stdin = strings.NewReader("unset HISTFILE\n" + script + "\nexit $?\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	Expect(err).NotTo(HaveOccurred(), "login: %s\n%s\n%s", script, out, stderr.String())
	return strings.TrimSpace(string(out))
}

func (t providerTool) file(home string) string {
	if filepath.IsAbs(t.path) {
		return t.path
	}
	return filepath.Join(home, t.path)
}

func (r *providerRun) checkTool(t providerTool) {
	GinkgoHelper()
	file := t.file(r.home)
	Expect(file).To(BeAnExistingFile())
	// mise activation defines a shell function with the same name.
	actual := r.login("type -P " + t.command)
	Expect(actual).To(Equal(file), "%s must resolve to its %s install", t.command, t.provider)
	command := t.command + " --version"
	if t.command == "nvim" {
		// The container has no FUSE device.
		Expect(checksum(file)).To(Equal(nvimDigest))
		command = "APPIMAGE_EXTRACT_AND_RUN=1 " + command
	}
	version, _, _ := strings.Cut(r.login(command), "\n")
	if t.command == "tree" {
		Expect(version).To(HavePrefix(t.version + " "))
		return
	}
	if t.command == "mise" {
		// The implicit bootstrap chooses the mise release, outside the application pins.
		Expect(version).To(MatchRegexp(`^[0-9]+\.[0-9]+\.[0-9]+`))
		return
	}
	Expect(version).To(Equal(t.version), "login version of %s", t.command)
}

// A login can also finish writing mise’s .auto_prune cache timestamp.
// Each signature describes the observed failure, including the complete delta.
func providerCheck(check string, assert func()) {
	GinkgoHelper()
	known := map[string]struct {
		issue     int
		signature string
	}{
		"mise removal":      {99009, `(?m)^Error: uninstall failed: manual removal required for \[mise\]: no uninstall command is configured; see each application's documentation for uninstall instructions, or configure uninstall_command$`},
		"apt order":         {99010, `^file order: \[rt-tree mise (?:Node\.js rt-python|rt-python Node\.js) rt-marked rt-prettier rt-ripgrep rt-neovim fd\]\n`},
		"dnf order":         {99010, `^file order: \[mise (?:Node\.js rt-python|rt-python Node\.js) rt-tree rt-marked rt-prettier rt-ripgrep rt-neovim\]\n`},
		"dry cache":         {99008, `^dry run changed home: \[\.cache \.cache/devex \.cache/devex/applications-[0-9a-f]{64}\.json\]\n`},
		"pip after mise":    {99001, `^install: exit status 1 \[failed rt-cowsay: failed to execute install command: exit status 1: rt-cowsay: pip is not available on this system\]\n`},
		"runtime libraries": {99002, `^unplanned packages: \[libsqlite3-0\]\n`},
		"mise activation":   {99003, `^unplanned startup action: mise activate bash in .bashrc\n`},
		"sudo home":         {99004, `^installed in /root only: \[mise node marked prettier python nvim\]\n`},
		"mise status":       {99005, `^mise: installed=false status=unknown issues=\[unsupported\]\n`},
		"pip status":        {1531, `^rt-cowsay: installed=false status=not_installed issues=\[\]\n`},
		"pip repeat":        {1531, `^reinstalled: \[rt-cowsay\] despite Requirement already satisfied: cowsay==6.1\n`},
		"sudo repeat":       {99004, `^repeat exit status 1: pip unavailable, installed \[mise\] despite mise already installed\n`},
		"repeat files":      {1531, `^changed paths: \[(?:\.cache/mise \.cache/mise/\.auto_prune )?\.local/state/devex \.local/state/devex/datastore\.db \.npm/_logs \.npm/_logs/debug\.log\]\n`},
		"sudo repeat files": {99004, `^changed paths: \[\.local/state/devex \.local/state/devex/datastore\.db (?:/root/\.cache/mise /root/\.cache/mise/\.auto_prune )?/root/\.npm/_logs /root/\.npm/_logs/debug\.log\]\n`},
		"shared runtime":    {99007, `^uninstall removed Node.js 22.14.0 and rt-prettier with no conflict\n`},
	}
	k, ok := known[check]
	if !ok {
		Expect(check).To(BeEmpty(), "unknown provider check")
		assert()
		return
	}
	runKnownCheck(check+" (entry in roundtrip_providers_test.go)", k.issue, k.signature, func(s string) { AddReportEntry(s, ReportEntryVisibilityAlways) }, assert)
}

func (r *providerRun) install() {
	GinkgoHelper()
	By("checking the dry run against the package database and home")
	root := r.rootFiles()
	if r.sudo {
		r.saveRoot()
	}
	pre := snapshotHomeAll(r.home)
	plan, stderr, err := r.run("install", "--dry-run")
	Expect(err).NotTo(HaveOccurred(), "%s\n%s", plan, stderr)
	dryChanges := diffChangedPaths(pre, snapshotHomeAll(r.home))
	providerCheck("dry cache", func() {
		Expect(dryChanges).To(BeEmpty(), "dry run changed home: %v\n", dryChanges)
	})
	Expect(installedPackages(r.home)).To(Equal(r.packages))
	Expect(r.rootFiles()).To(Equal(root))
	_, pathErr := os.Lstat(rgDir)
	Expect(os.IsNotExist(pathErr)).To(BeTrue(), "unexpected provider destination %s", rgDir)
	// The shared parser accepts single-channel defaults.
	apps, copies, backups, hooks, other := parseDryRun(strings.ReplaceAll(plan, "(official, default)", "(default)"))
	Expect(append(append(copies, backups...), other...)).To(BeEmpty(), "%s", plan)
	Expect(hooks).To(Equal([]string{"Post-install PATH: add " + rgDir + " to " + r.home + "/.bashrc"}))

	By("matching the plan to the real install and checking provider files")
	out, stderr, err := r.run("install")
	failures := regexp.MustCompile(`(?m)^failed [^ ]+: .+$`).FindAllString(out, -1)
	providerCheck("pip after mise", func() {
		Expect(err).NotTo(HaveOccurred(), "install: %v %v\n%s", err, failures, stderr)
	})
	var expected, completed, rootOnly, files []string
	for _, t := range providerTools() {
		expected = append(expected, t.app+" via "+t.provider)
		if t.provider == "pip" && err != nil {
			r.absent(t)
			continue
		}
		completed = append(completed, t.app)
		if r.sudo && !filepath.IsAbs(t.path) {
			if _, statErr := os.Lstat(t.file(r.home)); os.IsNotExist(statErr) {
				r.asRoot("test", "-x", t.file("/root"))
				rootOnly = append(rootOnly, t.command)
				files = append(files, t.file("/root"))
				Expect(r.login("type -P " + t.command + " || true")).To(Equal(r.original[t.command]))
				continue
			}
		}
		r.checkTool(t)
		files = append(files, t.file(r.home))
	}
	Expect(apps).To(Equal(expected), "dry-run apps, channels and order")
	Expect(installedLines(out)).To(Equal(completed), "completed installs must match the planned order:\n%s", out)
	r.checkOrder(completed, files)
	after := installedPackages(r.home)
	Expect(addedPackageNames(after, r.packages)).To(BeEmpty(), "unexpected removal or upgrade")
	pkgs := addedPackageNames(r.packages, after)
	if nativeMethod() == "apt" {
		Expect(after).To(ContainElements("tree\t2.1.1-2ubuntu3", "fd\t10.2.0"))
		Expect(pkgs).To(ContainElements("tree", "fd"))
		extra := slices.DeleteFunc(pkgs, func(p string) bool { return p == "tree" || p == "fd" })
		providerCheck("runtime libraries", func() {
			Expect(extra).To(BeEmpty(), "unplanned packages: %v\n%s", extra, plan)
		})
	} else {
		Expect(after).To(ContainElement("tree\t2.2.1-4.fc44"))
		Expect(pkgs).To(Equal([]string{"tree"}))
	}
	homeAfter := snapshotHomeAll(r.home)
	for _, name := range []string{".profile", ".bash_profile", ".bash_login", ".bash_logout", ".zshrc", ".zprofile", ".config/fish/config.fish"} {
		Expect(homeAfter[name]).To(Equal(pre[name]), "unplanned startup change: %s", name)
	}
	for path, rec := range homeAfter {
		Expect(rec.UID).To(Equal(uint32(os.Getuid())), "owner of %s", path)
		Expect(rec.GID).To(Equal(uint32(os.Getgid())), "group of %s", path)
	}
	bashrc, readErr := os.ReadFile(filepath.Join(r.home, ".bashrc"))
	Expect(readErr).NotTo(HaveOccurred())
	outside, entries := splitDevexBlock(string(bashrc))
	Expect(entries).To(HaveLen(1))
	Expect(entries[0]).To(ContainSubstring(rgDir))
	Expect(r.login("printf '%s' \"$PATH\"")).To(ContainSubstring(rgDir + ":"))
	skel, readErr := os.ReadFile("/etc/skel/.bashrc")
	Expect(readErr).NotTo(HaveOccurred())
	if r.sudo {
		changed := unexpectedRootChanges(root, r.rootFiles())
		for _, name := range changed {
			Expect(name).To(MatchRegexp(`^/root/(?:\.bashrc|\.npm(?:/.*)?|\.cache(?:/(?:mise|sigstore-rust)(?:/.*)?)?|\.config(?:/mise(?:/.*)?)?|\.local(?:/(?:bin(?:/(?:nvim|mise))?|(?:share|state)(?:/mise(?:/.*)?)?))?)$`), "unrelated root change: %s", name)
		}
		Expect(r.asRoot("cat", "/root/.bashrc")).To(ContainSubstring("mise activate bash"))
		Expect(r.asRoot("sha256sum", "/root/.local/bin/nvim")).To(HavePrefix(nvimDigest))
		providerCheck("sudo home", func() {
			Expect(rootOnly).To(BeEmpty(), "installed in /root only: %v\n", rootOnly)
			Expect(r.rootFiles()).To(Equal(root))
		})
		Expect(strings.TrimSpace(outside)).To(Equal(strings.TrimSpace(string(skel))))
	} else {
		Expect(r.rootFiles()).To(Equal(root))
		Expect(outside).To(HavePrefix(string(skel)))
		Expect(strings.Count(outside, "# Mise configuration")).To(Equal(1))
		Expect(outside).To(ContainSubstring("mise activate bash"))
		providerCheck("mise activation", func() {
			Expect(plan).To(ContainSubstring("mise activate bash"), "unplanned startup action: mise activate bash in .bashrc\n")
		})
		// Continue the pip checks from the PATH a fresh login actually provides.
		r.env["PATH"] = r.login("echo \"$PATH\"")
		if err != nil {
			retry, log, retryErr := r.run("install", "rt-cowsay")
			Expect(retryErr).NotTo(HaveOccurred(), "%s\n%s", retry, log)
			for _, t := range providerTools() {
				if t.provider == "pip" {
					r.checkTool(t)
				}
			}
		}
	}
}

// The CLI can print the planned order after batching several installs.
// Archives preserve modification times, so compare inode change times instead.
func (r *providerRun) checkOrder(planned, files []string) {
	GinkgoHelper()
	Expect(files).To(HaveLen(len(planned)))
	args := []string{"env", "TZ=UTC", "LC_ALL=C", "stat", "-c", "%z|%n", "--"}
	lines := nonEmptyLines(r.asRoot(slices.Concat(args, files)...))
	Expect(lines).To(HaveLen(len(files)))
	slices.Sort(lines)
	actual := make([]string, len(lines))
	for i, line := range lines {
		_, file, ok := strings.Cut(line, "|")
		Expect(ok).To(BeTrue(), "%s", line)
		idx := slices.Index(files, file)
		Expect(idx).To(BeNumerically(">=", 0), "unexpected install path %s", file)
		actual[i] = planned[idx]
	}
	providerCheck(nativeMethod()+" order", func() {
		Expect(actual).To(Equal(planned), "file order: %v\n%v", actual, lines)
	})
}

func installedLines(out string) []string {
	matches := regexp.MustCompile(`(?m)^installed (\S+)$`).FindAllStringSubmatch(out, -1)
	apps := make([]string, 0, len(matches))
	for _, match := range matches {
		apps = append(apps, match[1])
	}
	return apps
}

// Restore the pre-existing startup file as well as additions from the sudo bug.
func (r *providerRun) saveRoot() {
	GinkgoHelper()
	backup := strings.TrimSpace(r.asRoot("mktemp", "-d"))
	Expect(backup).To(HavePrefix("/tmp/tmp."))
	r.asRoot("cp", "-a", "/root/.", backup)
	DeferCleanup(func() {
		r.asRoot("bash", "-ec", `shopt -s dotglob nullglob
for name in /root/*; do
  if [[ ! -e "$1/${name##*/}" ]]; then rm -rf -- "$name"; fi
done
cp -a "$1/." /root/
rm -rf -- "$1"`, "restore", backup)
	})
}

func (r *providerRun) checkStatus() {
	GinkgoHelper()
	By("comparing each recorded provider with the files and native database")
	out, stderr, err := r.run("status", "--all", "--format", "json")
	start := jsonStart.FindStringIndex(out)
	Expect(start).NotTo(BeNil(), "%s\n%s", out, stderr)
	type statusRow struct {
		Name, Channel, Status string
		Installed             bool
		Issues                []string
	}
	var apps []statusRow
	Expect(json.Unmarshal([]byte(out[start[0]:]), &apps)).To(Succeed())
	var want []string
	for _, t := range providerTools() {
		if r.sudo && t.provider == "pip" {
			continue
		}
		want = append(want, t.app)
		idx := slices.IndexFunc(apps, func(i statusRow) bool { return i.Name == t.app })
		Expect(idx).To(BeNumerically(">=", 0), "missing %s in %s", t.app, out)
		a := apps[idx]
		Expect(a.Channel).To(Equal(t.provider))
		key := ""
		if t.command == "mise" {
			key = "mise status"
		}
		if t.command == "cowsay" {
			key = "pip status"
		}
		providerCheck(key, func() {
			Expect(a.Installed).To(BeTrue(), "%s: installed=%t status=%s issues=%v\n", a.Name, a.Installed, a.Status, a.Issues)
			Expect(a.Status).To(Or(Equal("healthy"), Equal("warning")))
		})
	}
	Expect(apps).To(HaveLen(len(want)))
	if r.sudo {
		Expect(err).NotTo(HaveOccurred(), "%s", stderr)
	} else {
		Expect(stderr).To(ContainSubstring("some applications are missing or could not be checked"))
	}
}

var npmLog = regexp.MustCompile(`^(?:/root/)?\.npm/_logs/[0-9T_.Z-]+-debug-0\.log$`)

// /root can contain a full runtime tree, so use one find instead of a stat per file.
func (r *providerRun) rootFiles() map[string]string {
	entries := map[string]string{}
	for _, line := range nonEmptyLines(r.asRoot("find", "/root", "-mindepth", "1", "-printf", "%p|%m|%U:%G|%s|%T@|%y|%l\\n")) {
		p, meta, ok := strings.Cut(line, "|")
		Expect(ok).To(BeTrue())
		entries[p] = meta
	}
	return entries
}

func (r *providerRun) repeat() {
	GinkgoHelper()
	By("repeating the install without changing packages or provider files")
	before := snapshotHomeForRepeat(r.home)
	root := r.rootFiles()
	packages := installedPackages(r.home)
	rgBefore := snapshotHomeAll(rgDir)
	out, stderr, err := r.run("install")
	Expect(installedPackages(r.home)).To(Equal(packages))
	Expect(snapshotHomeAll(rgDir)).To(Equal(rgBefore))
	if r.sudo {
		providerCheck("sudo repeat", func() {
			keep := regexp.MustCompile(`(?m)^mise: /root/\.local/bin/mise is already at [0-9]+\.[0-9]+\.[0-9]+, keeping installed version$`)
			failed := regexp.MustCompile(`(?m)^failed [^ ]+: .+$`).FindAllString(out, -1)
			if slices.Equal(failed, []string{"failed rt-cowsay: failed to execute install command: exit status 1: rt-cowsay: pip is not available on this system"}) && (strings.Contains(out+stderr, "Mise is already installed") || keep.MatchString(stderr)) {
				Expect(err).NotTo(HaveOccurred(), "repeat %v: pip unavailable, installed %v despite mise already installed\n", err, installedLines(out))
			}
			Expect(err).NotTo(HaveOccurred(), "%s\n%s", out, stderr)
			Expect(installedLines(out)).To(BeEmpty())
		})
	} else {
		Expect(err).NotTo(HaveOccurred(), "%s\n%s", out, stderr)
		providerCheck("pip repeat", func() {
			if strings.Contains(out, "Requirement already satisfied: cowsay==6.1") {
				Expect(installedLines(out)).To(BeEmpty(), "reinstalled: %v despite Requirement already satisfied: cowsay==6.1\n", installedLines(out))
			}
			Expect(installedLines(out)).To(BeEmpty())
		})
	}
	for _, tool := range providerTools() {
		if tool.provider != "pip" && tool.app != "mise" {
			Expect(out).To(ContainSubstring("skipped " + tool.app + " (already installed)"))
		}
	}
	delta := diffChangedPaths(before, snapshotHomeForRepeat(r.home))
	delta = append(delta, unexpectedRootChanges(root, r.rootFiles())...)
	// npm rotates timestamped debug logs even on a read-only list.
	for i, path := range delta {
		if npmLog.MatchString(path) {
			delta[i] = filepath.Dir(path) + "/debug.log"
		}
	}
	slices.Sort(delta)
	delta = slices.Compact(delta)
	check := "repeat files"
	if r.sudo {
		check = "sudo repeat files"
	}
	providerCheck(check, func() { Expect(delta).To(BeEmpty(), "changed paths: %v\n", delta) })
}

func (r *providerRun) failures() {
	GinkgoHelper()
	By("failing a checksum and an npm version while an independent provider finishes")
	config := r.config
	r.config = filepath.Join(fixturePath("roundtrip-providers"), "fail.yaml")
	defer func() { r.config = config }()
	before := installedPackages(r.home)
	out, stderr, err := r.run("install")
	var exit *exec.ExitError
	Expect(errors.As(err, &exit)).To(BeTrue(), "%s\n%s", out, stderr)
	Expect(exit.ExitCode()).To(Equal(1))
	Expect(out).To(MatchRegexp(`(?m)^failed rt-bad-download: .*artifact checksum mismatch$`))
	Expect(out).To(MatchRegexp(`(?m)^failed rt-bad-version: .*npm error code ETARGET$`))
	Expect(out).To(ContainSubstring("No matching version found for yaml@9999.0.0."))
	Expect(out + stderr).To(ContainSubstring("rt-blocked: dependency failed"))
	Expect(out).NotTo(ContainSubstring("installing rt-blocked..."))
	Expect(installedLines(out)).To(Equal([]string{"rt-independent"}))
	pkgs := installedPackages(r.home)
	Expect(addedPackageNames(before, pkgs)).To(Equal([]string{"dos2unix"}))
	Expect(addedPackageNames(pkgs, before)).To(BeEmpty())
	pin := "7.5.6-1.fc44"
	if nativeMethod() == "apt" {
		pin = "7.5.1-1"
	}
	Expect(pkgs).To(ContainElement("dos2unix\t" + pin))
	Expect(r.login("command -v dos2unix")).To(Equal("/usr/bin/dos2unix"))
	for _, p := range []string{".local/bin/rt-bad-nvim", nodeDir + "bin/yaml", nodeDir + "lib/node_modules/yaml", nodeDir + "bin/json5", nodeDir + "lib/node_modules/json5"} {
		_, statErr := os.Lstat(filepath.Join(r.home, p))
		Expect(os.IsNotExist(statErr)).To(BeTrue(), "failed or blocked artifact remained: %s", p)
	}
	tracked := installedApps(r.home, r.config)
	Expect(tracked).To(ContainElement("rt-independent"))
	for _, name := range []string{"rt-bad-version", "rt-bad-download", "rt-blocked"} {
		Expect(tracked).NotTo(ContainElement(name))
	}
	r.uninstall("rt-independent")
	Expect(installedPackages(r.home)).To(Equal(before))
	r.absent(providerTool{command: "dos2unix", path: "/usr/bin/dos2unix"})
}

func (r *providerRun) uninstall(app string) {
	GinkgoHelper()
	out, stderr, err := r.run("uninstall", "--apps", app, "--force")
	Expect(err).NotTo(HaveOccurred(), "remove %s: %s\n%s", app, out, stderr)
}

func (r *providerRun) remove() {
	GinkgoHelper()
	By("removing one consumer, trying to remove a shared runtime, then removing its last consumer")
	tools := map[string]providerTool{}
	for _, t := range providerTools() {
		tools[t.command] = t
	}
	r.uninstall("rt-marked")
	r.absent(tools["marked"])
	Expect(filepath.Join(r.home, nodeDir, "lib/node_modules/marked")).NotTo(BeADirectory())
	r.checkTool(tools["node"])
	r.checkTool(tools["prettier"])
	out, stderr, err := r.run("uninstall", "--apps", "Node.js", "--force")
	providerCheck("shared runtime", func() {
		if err == nil && strings.Contains(out+stderr, "Removed tools: node") && strings.Contains(out, "Successfully uninstalled") {
			Expect(err).To(HaveOccurred(), "uninstall removed Node.js 22.14.0 and rt-prettier with no conflict\n")
		}
		Expect(err).To(HaveOccurred(), "%s\n%s", out, stderr)
		r.checkTool(tools["node"])
		r.checkTool(tools["prettier"])
	})
	if err == nil {
		r.absent(tools["node"])
		r.absent(tools["prettier"])
		out, stderr, err = r.run("install", "rt-prettier")
		Expect(err).NotTo(HaveOccurred(), "%s\n%s", out, stderr)
		r.checkTool(tools["prettier"])
	}
	for _, cmd := range []string{"prettier", "node", "cowsay", "python", "nvim", "rg", "tree", "fd"} {
		t, ok := tools[cmd]
		if !ok {
			continue
		}
		r.uninstall(t.app)
		r.absent(t)
		if cmd == "prettier" {
			Expect(filepath.Join(r.home, nodeDir, "lib/node_modules/prettier")).NotTo(BeADirectory())
			r.checkTool(tools["node"])
		}
		if cmd == "cowsay" {
			Expect(filepath.Join(r.home, ".local/lib/python3.12/site-packages/cowsay")).NotTo(BeADirectory())
		}
	}
	Expect(packageNameSet(installedPackages(r.home))).NotTo(Or(HaveKey("tree"), HaveKey("fd"), HaveKey("dos2unix")))
	// The auto-added mise definition currently declares no uninstall command.
	out, stderr, err = r.run("uninstall", "--apps", "mise", "--force")
	providerCheck("mise removal", func() { Expect(err).NotTo(HaveOccurred(), "%s\n%s", out, stderr) })
	if err == nil {
		r.absent(tools["mise"])
	} else {
		r.checkTool(tools["mise"])
	}
}

func (r *providerRun) absent(t providerTool) {
	GinkgoHelper()
	_, err := os.Lstat(t.file(r.home))
	Expect(os.IsNotExist(err)).To(BeTrue(), "%s remained after uninstall", t.file(r.home))
	Expect(r.login("type -P "+t.command+" || true")).To(Equal(r.original[t.command]), "login path after removing %s", t.command)
}
