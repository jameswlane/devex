// Package vcshosttest checks the common contract of the two host plugins.
package vcshosttest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/vcshost"
)

const fakeCLI = `#!/bin/sh
set -eu
host=${GH_HOST:-${GITLAB_HOST:-}}
printf '%s %s\n' "$host" "$*" >> "$HOME/calls"
case "$1 $2" in
 'auth status')
   echo 'SECRET-status' >&2
   test -f "$HOME/session" ;;
 'auth login')
   test -t 0 && test -t 1 && test -t 2 || exit 7
   echo 'SECRET-login' >&2
   if test -n "${LOGIN_HELPER:-}"; then git config --global "credential.https://$host.helper" "!$LOGIN_HELPER auth git-credential"; fi
   case "${LOGIN:-success}" in
    failure) exit 3 ;;
    empty) exit 0 ;;
   esac
   : > "$HOME/session" ;;
 'auth setup-git')
   if test -n "${SETUP_FAIL:-}"; then git config --global "credential.https://$host.helper" store; exit 5; fi
   git config --global --replace-all "credential.https://$host.helper" ""
   git config --global --add "credential.https://$host.helper" '!gh auth git-credential' ;;
 'auth refresh')
   test -t 0 && test -t 1 || exit 7
   if test -n "${REFRESH_HELPER:-}"; then
     git config --global --replace-all "credential.https://$host.helper" ""
     git config --global --add "credential.https://$host.helper" '!gh auth git-credential'
   fi
   : > "$HOME/refreshed" ;;
 'ssh-key list')
   if test -f "$HOME/scopeless" && ! test -f "$HOME/refreshed"; then
     echo 'warning:  HTTP 404: Not Found' >&2
     echo 'This API operation needs the "admin:public_key" scope. To request it, run:  gh auth refresh -h github.com -s admin:public_key' >&2
     exit 0
   fi
   if test -f "$HOME/upload"; then
     test -n "${PUBLIC:-}" || read -r PUBLIC < "$HOME/id.pub"
     if test -n "${GH_HOST:-}"; then
       printf 'first key\t%s old-comment\t2026-10-01\t89\tauthentication\n' "$PUBLIC"
     else
       printf '[{"id":89,"key":"%s old-comment"}]\n' "$PUBLIC"
     fi
   elif test -z "${GH_HOST:-}"; then echo '[]'; fi ;;
 'ssh-key add')
   test "$3" = "$HOME/id.pub"
   test "$4" = --title
   test "$5" = "My machine"
   if test -n "${RACE:-}"; then echo "Public key already exists on your account" >&2; exit 0; fi
   if test -n "${READ_ONLY:-}"; then echo 'This API operation needs the "admin:public_key" scope. To request it, run:  gh auth refresh -h github.com -s admin:public_key' >&2; exit 1; fi
   : > "$HOME/upload" ;;
 'ssh-key delete') test "$3" = 89 ;;
 *) exit 4 ;;
esac
`

// Specs is registered by each plugin's own suite against its actual handler.
func Specs(newPlugin func() *vcshost.Plugin, binary, host string) {
	sudoSpecs(newPlugin, binary, host)

	ginkgo.Context("CLI operations", func() {
		var home, path string
		var plugin *vcshost.Plugin
		var settings vcshost.Settings
		var item vcshost.Item
		ginkgo.BeforeEach(func() {
			if runtime.GOOS == "windows" {
				ginkgo.Skip("POSIX CLI fixtures")
			}
			t := ginkgo.GinkgoT()
			home = t.TempDir()
			for _, name := range []string{"HOME", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR", "GH_CONFIG_DIR", "GLAB_CONFIG_DIR"} {
				t.Setenv(name, home)
			}
			for _, name := range []string{"GH_HOST", "GITLAB_HOST", "DEVEX_UNATTENDED", "CI", "LOGIN", "RACE", "REFRESH_HELPER", "SETUP_FAIL", "READ_ONLY", "LOGIN_HELPER"} {
				t.Setenv(name, "")
			}
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
			git, err := exec.LookPath("git")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(os.Symlink(git, filepath.Join(home, "git"))).To(gomega.Succeed())
			path = filepath.Join(home, binary)
			gomega.Expect(os.WriteFile(path, []byte(fakeCLI), 0700)).To(gomega.Succeed())
			t.Setenv("PATH", home)
			plugin = newPlugin()
			settings = vcshost.Settings{}
			item = vcshost.Item{}
		})
		calls := func() string { data, _ := os.ReadFile(filepath.Join(home, "calls")); return string(data) }
		run := func(ctx context.Context, command string) ([]sdk.Result, error) {
			req := sdk.NewRequest(command)
			req.Settings, _ = sdk.MarshalSettings(settings)
			if item.Path != "" || item.Undo != nil || item.UploadKey {
				raw, _ := sdk.MarshalItem(item)
				req.Items = []json.RawMessage{raw}
			}
			results, err := plugin.ExecuteRequest(ctx, req, nil)
			data, _ := json.Marshal(results)
			gomega.Expect(string(data)).NotTo(gomega.ContainSubstring("SECRET"))
			return results, err
		}
		success := func(ctx context.Context, command string) vcshost.Report {
			results, err := run(ctx, command)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(results).To(gomega.HaveLen(1))
			var report vcshost.Report
			gomega.Expect(json.Unmarshal(results[0].Data, &report)).To(gomega.Succeed())
			return report
		}
		ginkgo.It("verifies the catalog requirement and identifies missing binaries", func(ctx ginkgo.SpecContext) {
			gomega.Expect(success(ctx, "ensure-installed").Hosts).To(gomega.Equal([]string{host}))
			gomega.Expect(os.Remove(path)).To(gomega.Succeed())
			_, err := run(ctx, "ensure-installed")
			gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring(binary + " is missing from PATH")))
		})
		ginkgo.It("keeps existing sign-in unchanged", func(ctx ginkgo.SpecContext) {
			gomega.Expect(os.WriteFile(filepath.Join(home, "session"), nil, 0600)).To(gomega.Succeed())
			gomega.Expect(success(ctx, "auth").Changes).To(gomega.ContainElement(gomega.ContainSubstring("already signed in")))
			gomega.Expect(calls()).To(gomega.Equal(host + " auth status --hostname " + host + "\n"))
		})
		ginkgo.It("hands all three login streams to a terminal and verifies sign-in", func(ctx ginkgo.SpecContext) {
			terminal()
			settings.GitProtocol = "ssh"
			item.UploadKey = true
			report := success(ctx, "auth")
			gomega.Expect(report.Changes).To(gomega.ContainElement(gomega.ContainSubstring("auth logout")))
			gomega.Expect(calls()).To(gomega.ContainSubstring("auth login --hostname " + host + " --git-protocol ssh"))
			gomega.Expect(strings.Count(calls(), "auth status")).To(gomega.Equal(2))
			if binary == "gh" {
				gomega.Expect(calls()).To(gomega.ContainSubstring("--skip-ssh-key --scopes admin:public_key"))
			}
		})
		ginkgo.Context("when a GitHub session lacks the admin:public_key scope", func() {
			ginkgo.BeforeEach(func() {
				if binary != "gh" {
					ginkgo.Skip("GitHub scopes only")
				}
				gomega.Expect(os.WriteFile(filepath.Join(home, "session"), nil, 0600)).To(gomega.Succeed())
				gomega.Expect(os.WriteFile(filepath.Join(home, "scopeless"), nil, 0600)).To(gomega.Succeed())
				item.UploadKey = true
			})
			ginkgo.It("refreshes the scope on a terminal", func(ctx ginkgo.SpecContext) {
				terminal()
				report := success(ctx, "auth")
				gomega.Expect(report.Changes).To(gomega.ContainElement(gomega.ContainSubstring("admin:public_key scope")))
				gomega.Expect(calls()).To(gomega.ContainSubstring("auth refresh --hostname " + host + " --scopes admin:public_key"))
			})
			ginkgo.It("records Git helpers that the refresh configures", func(ctx ginkgo.SpecContext) {
				terminal()
				ginkgo.GinkgoT().Setenv("REFRESH_HELPER", "1")
				report := success(ctx, "auth")
				gomega.Expect(report.Undo).NotTo(gomega.BeEmpty())
				gomega.Expect(report.Undo[0].Host).To(gomega.Equal(host))
			})
			ginkgo.It("names the refresh command when unattended", func(ctx ginkgo.SpecContext) {
				report := success(sdk.WithUnattended(ctx), "auth-status")
				gomega.Expect(report.NextStep).To(gomega.ContainSubstring("gh auth refresh --hostname " + host + " --scopes admin:public_key"))
				gomega.Expect(calls()).NotTo(gomega.ContainSubstring("auth refresh"))
			})
			ginkgo.It("explains the missing scope instead of uploading", func(ctx ginkgo.SpecContext) {
				item = vcshost.Item{Path: filepath.Join(home, "id.pub")}
				public, _, err := ed25519.GenerateKey(rand.Reader)
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
				key, err := ssh.NewPublicKey(public)
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
				gomega.Expect(os.WriteFile(item.Path, ssh.MarshalAuthorizedKey(key), 0600)).To(gomega.Succeed())
				_, err = run(ctx, "ssh-key")
				gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("gh auth refresh --hostname " + host)))
				gomega.Expect(calls()).NotTo(gomega.ContainSubstring("ssh-key add"))
			})
		})
		ginkgo.It("explains a read-only key scope when the upload fails", func(ctx ginkgo.SpecContext) {
			if binary != "gh" {
				ginkgo.Skip("GitHub scopes only")
			}
			public, _, err := ed25519.GenerateKey(rand.Reader)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			key, err := ssh.NewPublicKey(public)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			item.Path = filepath.Join(home, "id.pub")
			gomega.Expect(os.WriteFile(item.Path, ssh.MarshalAuthorizedKey(key), 0600)).To(gomega.Succeed())
			settings.SSHKeyTitle = "My machine"
			ginkgo.GinkgoT().Setenv("READ_ONLY", "1")
			_, err = run(ctx, "ssh-key")
			gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("gh auth refresh --hostname " + host)))
		})
		ginkgo.It("keeps the undo record of a partly failed itemless setup-git", func(ctx ginkgo.SpecContext) {
			if binary != "gh" {
				ginkgo.Skip("glab writes helpers itself")
			}
			ginkgo.GinkgoT().Setenv("SETUP_FAIL", "1")
			req := sdk.NewRequest("setup-git")
			req.Settings, _ = sdk.MarshalSettings(settings)
			resp, _ := sdktest.RunProvider(ctx, plugin, req)
			gomega.Expect(resp.Results).To(gomega.HaveLen(1))
			var report vcshost.Report
			gomega.Expect(json.Unmarshal(resp.Results[0].Data, &report)).To(gomega.Succeed())
			gomega.Expect(report.Undo).To(gomega.HaveLen(1))
		})
		ginkgo.It("leads the helper a symlinked CLI wrote at login with a reset, and login undo still applies", func(ctx ginkgo.SpecContext) {
			if binary != "glab" {
				ginkgo.Skip("gh login and setup-git write the same helper")
			}
			realPath := filepath.Join(home, "real", binary)
			gomega.Expect(os.MkdirAll(filepath.Dir(realPath), 0700)).To(gomega.Succeed())
			gomega.Expect(os.Rename(path, realPath)).To(gomega.Succeed())
			gomega.Expect(os.Symlink(realPath, path)).To(gomega.Succeed())
			terminal()
			ginkgo.GinkgoT().Setenv("LOGIN_HELPER", realPath)
			login := success(ctx, "auth")
			gomega.Expect(login.Undo).To(gomega.HaveLen(1))
			gomega.Expect(success(ctx, "setup-git").Undo).To(gomega.BeEmpty())
			out, _ := exec.CommandContext(ctx, "git", "config", "--global", "--get-all", "credential.https://"+host+".helper").Output()
			gomega.Expect(string(out)).To(gomega.Equal("\n!"+realPath+" auth git-credential\n"), "the reset entry keeps an inherited helper from answering first")
			item = vcshost.Item{Undo: &login.Undo[0]}
			success(ctx, "undo")
			out, _ = exec.CommandContext(ctx, "git", "config", "--global", "--get-all", "credential.https://"+host+".helper").Output()
			gomega.Expect(string(out)).To(gomega.BeEmpty())
		})
		ginkgo.It("undoes a recorded change even when current settings are invalid", func(ctx ginkgo.SpecContext) {
			report := success(ctx, "setup-git")
			gomega.Expect(report.Undo).To(gomega.HaveLen(1))
			item = vcshost.Item{Undo: &report.Undo[0]}
			settings = vcshost.Settings{Hosts: []string{"https://bad.example.org"}}
			success(ctx, "undo")
		})
		ginkgo.It("accepts the quoted helper gh writes for a path with spaces", func(ctx ginkgo.SpecContext) {
			key := "credential.https://" + host + ".helper"
			self, err := exec.LookPath(binary)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(exec.CommandContext(ctx, "git", "config", "--global", "--replace-all", key, "").Run()).To(gomega.Succeed())
			gomega.Expect(exec.CommandContext(ctx, "git", "config", "--global", "--add", key, "!'"+self+"' auth git-credential").Run()).To(gomega.Succeed())
			_, err = run(ctx, "setup-git")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
		})
		ginkgo.DescribeTable("rejects unsuccessful login", func(ctx ginkgo.SpecContext, mode string) {
			terminal()
			ginkgo.GinkgoT().Setenv("LOGIN", mode)
			_, err := run(ctx, "auth")
			gomega.Expect(err).To(gomega.HaveOccurred())
			gomega.Expect(calls()).To(gomega.ContainSubstring("auth login"))
		}, ginkgo.Entry("CLI error", "failure"), ginkgo.Entry("status still fails", "empty"))
		ginkgo.It("skips login on an unattended terminal", func(ctx ginkgo.SpecContext) {
			terminal()
			ginkgo.GinkgoT().Setenv("CI", "true")
			gomega.Expect(success(ctx, "auth").NextStep).To(gomega.ContainSubstring(binary + " auth login"))
			gomega.Expect(calls()).NotTo(gomega.ContainSubstring("auth login"))
		})
		ginkgo.It("handles each enterprise or self-managed host once", func(ctx ginkgo.SpecContext) {
			settings.Hosts = []string{"code.example.org", "other.example.org", "code.example.org"}
			results, err := run(sdk.WithUnattended(ctx), "auth-status")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(results).To(gomega.HaveLen(2))
			gomega.Expect(calls()).To(gomega.Equal("code.example.org auth status --hostname code.example.org\nother.example.org auth status --hostname other.example.org\n"))
		})
		ginkgo.It("rejects invalid settings before starting the CLI", func(ctx ginkgo.SpecContext) {
			settings.GitProtocol = "http"
			_, err := run(ctx, "auth")
			gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("git_protocol")))
			settings = vcshost.Settings{Hosts: []string{"-unsafe"}}
			_, err = run(ctx, "auth")
			gomega.Expect(err).To(gomega.HaveOccurred())
			gomega.Expect(calls()).To(gomega.BeEmpty())
		})
		ginkgo.It("uploads only a new public key and ties undo to the returned ID and body", func(ctx ginkgo.SpecContext) {
			public, _, err := ed25519.GenerateKey(rand.Reader)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			key, err := ssh.NewPublicKey(public)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			body := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
			ginkgo.GinkgoT().Setenv("PUBLIC", body)
			item.Path = filepath.Join(home, "id.pub")
			gomega.Expect(os.WriteFile(item.Path, []byte(body+" new-comment\n"), 0600)).To(gomega.Succeed())
			settings.SSHKeyTitle = "My machine"
			added := success(ctx, "ssh-key")
			gomega.Expect(added.Undo).To(gomega.HaveLen(1))
			gomega.Expect(added.Undo[0].KeyID).To(gomega.Equal(int64(89)))
			kept := success(ctx, "ssh-key")
			gomega.Expect(kept.Undo).To(gomega.BeEmpty())
			gomega.Expect(kept.Changes).To(gomega.ContainElement(gomega.ContainSubstring("unchanged")))
			gomega.Expect(strings.Count(calls(), "ssh-key add")).To(gomega.Equal(1))
			item = vcshost.Item{Undo: &added.Undo[0]}
			ginkgo.GinkgoT().Setenv("PUBLIC", "ssh-ed25519 different")
			_, err = run(ctx, "undo")
			gomega.Expect(err).To(gomega.HaveOccurred())
			gomega.Expect(calls()).NotTo(gomega.ContainSubstring("ssh-key delete"))
			ginkgo.GinkgoT().Setenv("PUBLIC", body)
			success(ctx, "undo")
			gomega.Expect(calls()).To(gomega.ContainSubstring("ssh-key delete 89"))
			if binary == "gh" {
				gomega.Expect(os.Remove(filepath.Join(home, "upload"))).To(gomega.Succeed())
				ginkgo.GinkgoT().Setenv("RACE", "1")
				item = vcshost.Item{Path: filepath.Join(home, "id.pub")}
				gomega.Expect(success(ctx, "ssh-key").Undo).To(gomega.BeEmpty())
			}
		})
		ginkgo.It("refuses private or malformed key content without contacting a host", func(ctx ginkgo.SpecContext) {
			item.Path = filepath.Join(home, "id.pub")
			gomega.Expect(os.WriteFile(item.Path, []byte("SECRET-private"), 0600)).To(gomega.Succeed())
			_, err := run(ctx, "ssh-key")
			gomega.Expect(err).To(gomega.HaveOccurred())
			gomega.Expect(calls()).To(gomega.BeEmpty())
		})
		ginkgo.It("restores all previous values and preserves later edits", func(ctx ginkgo.SpecContext) {
			key := "credential.https://" + host + ".helper"
			git := func(args ...string) string {
				data, err := exec.CommandContext(ctx, "git", append([]string{"config", "--global"}, args...)...).Output()
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
				return string(data)
			}
			git("--add", key, "cache")
			git("--add", key, "store")
			report := success(ctx, "setup-git")
			gomega.Expect(report.Undo).To(gomega.HaveLen(1))
			gomega.Expect(git("--get-all", key)).To(gomega.Equal("\n!" + binary + " auth git-credential\n"))
			gomega.Expect(success(ctx, "setup-git").Undo).To(gomega.BeEmpty())
			if binary == "gh" {
				gomega.Expect(calls()).To(gomega.ContainSubstring("auth setup-git --hostname " + host))
			}
			item = vcshost.Item{Undo: &report.Undo[0]}
			success(ctx, "undo")
			gomega.Expect(git("--get-all", key)).To(gomega.Equal("cache\nstore\n"))
			git("--replace-all", key, "manager")
			_, err := run(ctx, "undo")
			gomega.Expect(err).To(gomega.HaveOccurred())
			gomega.Expect(git("--get-all", key)).To(gomega.Equal("manager\n"))
		})
		ginkgo.It("restores the whole previous chain or leaves the current chain when Git config is locked", func(ctx ginkgo.SpecContext) {
			key := "credential.https://" + host + ".helper"
			git := func(args ...string) string {
				data, err := exec.CommandContext(ctx, "git", append([]string{"config", "--global"}, args...)...).Output()
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
				return string(data)
			}
			// A dotfile manager's symlink stays a symlink.
			target := filepath.Join(home, "dotfiles-gitconfig")
			gomega.Expect(os.WriteFile(target, nil, 0600)).To(gomega.Succeed())
			gomega.Expect(os.Symlink(target, filepath.Join(home, ".gitconfig"))).To(gomega.Succeed())
			git("--add", key, "cache")
			git("--add", key, "store")
			report := success(ctx, "setup-git")
			gomega.Expect(report.Undo).To(gomega.HaveLen(1))
			chain := git("--get-all", key)
			item = vcshost.Item{Undo: &report.Undo[0]}

			// Another writer holds the lock before the restore starts.
			lock := target + ".lock"
			gomega.Expect(os.WriteFile(lock, nil, 0600)).To(gomega.Succeed())
			_, err := run(ctx, "undo")
			gomega.Expect(err).To(gomega.HaveOccurred())
			gomega.Expect(git("--get-all", key)).To(gomega.Equal(chain))
			gomega.Expect(os.Remove(lock)).To(gomega.Succeed())

			// The lock is taken partway: the first value is written, the next
			// --add cannot lock the file.
			real, err := os.Readlink(filepath.Join(home, "git"))
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(os.Remove(filepath.Join(home, "git"))).To(gomega.Succeed())
			wrapper := "#!/bin/sh\ncase \" $* \" in *\" --add credential.\"*) echo 'error: could not lock config file' >&2; exit 255 ;; esac\nexec '" + real + "' \"$@\"\n"
			gomega.Expect(os.WriteFile(filepath.Join(home, "git"), []byte(wrapper), 0700)).To(gomega.Succeed())
			_, err = run(ctx, "undo")
			gomega.Expect(err).To(gomega.HaveOccurred())
			gomega.Expect(git("--get-all", key)).To(gomega.Equal(chain), "a failed restore leaves the current chain")
			gomega.Expect(lock).NotTo(gomega.BeAnExistingFile())

			gomega.Expect(os.Remove(filepath.Join(home, "git"))).To(gomega.Succeed())
			gomega.Expect(os.Symlink(real, filepath.Join(home, "git"))).To(gomega.Succeed())
			success(ctx, "undo")
			gomega.Expect(git("--get-all", key)).To(gomega.Equal("cache\nstore\n"))
			gomega.Expect(os.Readlink(filepath.Join(home, ".gitconfig"))).To(gomega.Equal(target))
			gomega.Expect(filepath.Join(home, "dotfiles-gitconfig.lock")).NotTo(gomega.BeAnExistingFile())
		})
		ginkgo.It("never saves an embedded helper secret", func(ctx ginkgo.SpecContext) {
			gomega.Expect(exec.CommandContext(ctx, "git", "config", "--global", "credential.https://"+host+".helper", "!echo SECRET-token").Run()).To(gomega.Succeed())
			_, err := run(ctx, "setup-git")
			gomega.Expect(err).To(gomega.HaveOccurred())
			gomega.Expect(err.Error()).NotTo(gomega.ContainSubstring("SECRET"))
		})
	})

	ginkgo.Describe("command arguments", func() {
		var (
			argPlugin   *vcshost.Plugin
			argRecorder *sdktest.Recorder
			argHome     string
			gitConfig   string
			pubKeyPath  string
		)

		ginkgo.BeforeEach(func() {
			t := ginkgo.GinkgoT()
			argHome = t.TempDir()
			t.Setenv("HOME", argHome)
			t.Setenv("USERPROFILE", argHome)
			gitConfig = filepath.Join(argHome, ".gitconfig")
			t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
			argRecorder = sdktest.NewRecorder(t, binary, "git")
			argPlugin = newPlugin()

			public, _, err := ed25519.GenerateKey(rand.Reader)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			key, err := ssh.NewPublicKey(public)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			pubKeyPath = filepath.Join(argHome, "id.pub")
			gomega.Expect(os.WriteFile(pubKeyPath, ssh.MarshalAuthorizedKey(key), 0o600)).To(gomega.Succeed())
		})

		noCallsOrWrites := func() {
			gomega.Expect(argRecorder.Calls(binary)).To(gomega.BeEmpty())
			gomega.Expect(argRecorder.Calls("git")).To(gomega.BeEmpty())
			gomega.Expect(gitConfig).NotTo(gomega.BeAnExistingFile())
		}

		ginkgo.It("refuses any argument for ensure-installed before dry-run", func(ctx ginkgo.SpecContext) {
			for _, dryRun := range []bool{false, true} {
				req := sdktest.NewRequest("ensure-installed").DryRun(dryRun).Item(vcshost.Item{ID: host}).Build()
				_, err := sdktest.RunProvider(ctx, argPlugin, req)
				gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("ensure-installed takes no arguments")))
			}
			noCallsOrWrites()
		})

		ginkgo.DescribeTable("refuses mismatched, multiple, or multi-host named items",
			func(ctx ginkgo.SpecContext, command string) {
				cases := []struct {
					settings vcshost.Settings
					items    []vcshost.Item
				}{
					{items: []vcshost.Item{{ID: "nonsense"}}},
					{items: []vcshost.Item{{ID: host}, {ID: "other.example.org"}}},
					{
						settings: vcshost.Settings{Hosts: []string{host, "other.example.org"}},
						items:    []vcshost.Item{{ID: host}},
					},
					{
						settings: vcshost.Settings{Hosts: []string{host, "other.example.org"}},
						items:    []vcshost.Item{{UploadKey: true}},
					},
				}
				for _, tc := range cases {
					for _, dryRun := range []bool{false, true} {
						b := sdktest.NewRequest(command).DryRun(dryRun).Unattended(true).Settings(tc.settings)
						for _, it := range tc.items {
							b = b.Item(it)
						}
						_, err := sdktest.RunProvider(ctx, argPlugin, b.Build())
						gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("hosts setting")))
					}
				}
				noCallsOrWrites()
			},
			ginkgo.Entry("auth", "auth"),
			ginkgo.Entry("auth-status", "auth-status"),
			ginkgo.Entry("setup-git", "setup-git"),
		)

		ginkgo.DescribeTable("accepts a single item matching the normalized configured host",
			func(ctx ginkgo.SpecContext, command string) {
				req := sdktest.NewRequest(command).
					DryRun(true).
					Settings(vcshost.Settings{Hosts: []string{host}}).
					Item(vcshost.Item{ID: strings.ToUpper(host), UploadKey: true}).
					Build()
				resp, err := sdktest.RunProvider(ctx, argPlugin, req)
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
				res, ok := resp.ResultFor(strings.ToUpper(host))
				gomega.Expect(ok).To(gomega.BeTrue(), "%+v", resp.Results)
				gomega.Expect(res.Status).To(gomega.Equal(sdk.StatusSkipped))
				noCallsOrWrites()
			},
			ginkgo.Entry("auth", "auth"),
			ginkgo.Entry("auth-status", "auth-status"),
			ginkgo.Entry("setup-git", "setup-git"),
		)

		ginkgo.It("refuses ssh-key with wrong item count, mismatched host, or multiple hosts before dry-run", func(ctx ginkgo.SpecContext) {
			for _, dryRun := range []bool{false, true} {
				_, err := sdktest.RunProvider(ctx, argPlugin, sdktest.NewRequest("ssh-key").DryRun(dryRun).Build())
				gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("expected one SSH public key")))

				_, err = sdktest.RunProvider(ctx, argPlugin, sdktest.NewRequest("ssh-key").DryRun(dryRun).
					Item(vcshost.Item{ID: host, Path: pubKeyPath}).
					Item(vcshost.Item{ID: "other.example.org", Path: pubKeyPath}).Build())
				gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("expected one SSH public key")))

				_, err = sdktest.RunProvider(ctx, argPlugin, sdktest.NewRequest("ssh-key").DryRun(dryRun).
					Item(vcshost.Item{ID: "nonsense", Path: pubKeyPath}).Build())
				gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("hosts setting")))

				_, err = sdktest.RunProvider(ctx, argPlugin, sdktest.NewRequest("ssh-key").DryRun(dryRun).
					Settings(vcshost.Settings{Hosts: []string{host, "other.example.org"}}).
					Item(vcshost.Item{ID: host, Path: pubKeyPath}).Build())
				gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("hosts setting")))

				_, err = sdktest.RunProvider(ctx, argPlugin, sdktest.NewRequest("ssh-key").DryRun(dryRun).
					Settings(vcshost.Settings{Hosts: []string{host, "other.example.org"}}).
					Item(vcshost.Item{Path: pubKeyPath}).Build())
				gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("hosts setting")))
			}
			noCallsOrWrites()
		})

		ginkgo.It("accepts ssh-key when the item ID matches the single normalized host", func(ctx ginkgo.SpecContext) {
			req := sdktest.NewRequest("ssh-key").
				DryRun(true).
				Settings(vcshost.Settings{Hosts: []string{host}}).
				Item(vcshost.Item{ID: strings.ToUpper(host), Path: pubKeyPath}).
				Build()
			resp, err := sdktest.RunProvider(ctx, argPlugin, req)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			res, ok := resp.ResultFor(strings.ToUpper(host))
			gomega.Expect(ok).To(gomega.BeTrue(), "%+v", resp.Results)
			gomega.Expect(res.Status).To(gomega.Equal(sdk.StatusSkipped))
			noCallsOrWrites()
		})
	})
}
