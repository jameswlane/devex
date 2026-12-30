package vcshosttest

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/vcshost"
)

// Like sudo, the fake drops the caller's environment before it runs a command,
// except XDG_CONFIG_HOME when SUDO_KEEPS stands in for an env_keep rule. It
// refuses a command line that shows a value marked off-the-record.
// It can't change the account, so it marks the command with the user's name.
const fakeSudo = `#!/bin/sh
if [ -n "${SUDO_REFUSES:-}" ]; then echo "sudo: a password is required" >&2; exit 1; fi
case "$*" in *off-the-record*) echo "private value on the command line" >&2; exit 1 ;; esac
while [ "$1" != "--" ]; do
	if [ "$1" = "-u" ]; then account=$2; fi
	shift
done
shift
if [ -n "${SUDO_KEEPS:-}" ]; then set -- env XDG_CONFIG_HOME="$XDG_CONFIG_HOME" "$@"; fi
exec env -i PATH="$PATH" RAN_AS="$account" "$@"
`

// Main is a plugin suite's TestMain. Under sudo a plugin starts its own
// executable again, which in a suite is the test binary, so Main serves that
// request instead of running the specs a second time.
func Main(m *testing.M, newPlugin func() *vcshost.Plugin) {
	if len(os.Args) > 1 && os.Args[1] == "--request" {
		sdk.Serve(newPlugin())
	}
	os.Exit(m.Run())
}

// sudoSpecs covers a plugin that sudo started: it acts for the account behind
// sudo, and only plain root keeps root's own sign-in and configuration.
func sudoSpecs(newPlugin func() *vcshost.Plugin, binary, host string) {
	ginkgo.Context("under sudo", func() {
		var rootHome, rootUID, aliceHome, accounts string
		helperKey := "credential.https://" + host + ".helper"

		// elevate makes the plugin see the process sudo leaves behind: root,
		// with the invoking account in SUDO_USER, or no account for plain root.
		elevate := func(sudoUser string) {
			original := sdk.NewPrivilegeResolver
			ginkgo.DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
			ginkgo.GinkgoT().Setenv("SUDO_USER", sudoUser)
			known := map[string]*user.User{
				"root":  {Username: "root", Uid: rootUID, Gid: "0", HomeDir: rootHome},
				"alice": {Username: "alice", Uid: "4242", Gid: "4242", HomeDir: aliceHome},
			}
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated:    true,
					CurrentUser: func() (*user.User, error) { return known["root"], nil },
					LookupUser: func(name string) (*user.User, error) {
						if account, ok := known[name]; ok {
							return account, nil
						}
						return nil, user.UnknownUserError(name)
					},
					Getenv: os.Getenv,
				}
			}
		}
		run := func(ctx context.Context, command string, item *vcshost.Item) (vcshost.Report, error) {
			ginkgo.GinkgoHelper()
			b := sdktest.NewRequest(command).Settings(vcshost.Settings{SSHKeyTitle: "My machine"})
			if item != nil {
				b = b.Item(*item)
			}
			resp, err := sdktest.RunProvider(ctx, newPlugin(), b.Build())
			gomega.Expect(resp.Results).To(gomega.HaveLen(1))
			var report vcshost.Report
			if len(resp.Results[0].Data) > 0 {
				gomega.Expect(json.Unmarshal(resp.Results[0].Data, &report)).To(gomega.Succeed())
			}
			return report, err
		}
		success := func(ctx context.Context, command string, item *vcshost.Item) vcshost.Report {
			ginkgo.GinkgoHelper()
			report, err := run(ctx, command, item)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			return report
		}
		// ranAs returns the account sudo switched to for every Git and hosting CLI
		// command.
		ranAs := func() []string {
			ginkgo.GinkgoHelper()
			data, err := os.ReadFile(accounts)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			return strings.Fields(string(data))
		}
		writeFile := func(path, content string, mode fs.FileMode) {
			ginkgo.GinkgoHelper()
			gomega.Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(gomega.Succeed())
			gomega.Expect(os.WriteFile(path, []byte(content), mode)).To(gomega.Succeed())
		}
		read := func(home, name string) string {
			ginkgo.GinkgoHelper()
			data, err := fs.ReadFile(os.DirFS(home), name)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			return string(data)
		}
		newKey := func(path string) *vcshost.Item {
			ginkgo.GinkgoHelper()
			// The plugins only read the public key, so any well-formed one will do.
			body := make([]byte, 32)
			_, err := rand.Read(body)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			key := ssh.Marshal(struct {
				Type string
				Body []byte
			}{ssh.KeyAlgoED25519, body})
			writeFile(path, ssh.KeyAlgoED25519+" "+base64.StdEncoding.EncodeToString(key)+"\n", 0o600)
			return &vcshost.Item{Path: path}
		}

		ginkgo.BeforeEach(func() {
			if runtime.GOOS == "windows" {
				ginkgo.Skip("sudo elevation doesn't apply on Windows")
			}
			t := ginkgo.GinkgoT()
			rootHome, rootUID, aliceHome = t.TempDir(), "0", t.TempDir()
			bin := t.TempDir()
			accounts = filepath.Join(bin, "accounts")
			record := "#!/bin/sh\necho \"${RAN_AS:-unswitched}\" >> '" + accounts + "'\n"
			git, err := exec.LookPath("git")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			writeFile(filepath.Join(bin, "git"), record+"exec '"+git+"' \"$@\"\n", 0o700)
			writeFile(filepath.Join(bin, binary), record+strings.TrimPrefix(fakeCLI, "#!/bin/sh\n"), 0o700)
			writeFile(filepath.Join(bin, "sudo"), fakeSudo, 0o700)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("HOME", rootHome)
			for _, name := range []string{"GH_HOST", "GITLAB_HOST", "PUBLIC", "RACE", "READ_ONLY", "SETUP_FAIL", "LOGIN", "LOGIN_HELPER", sdk.UnattendedEnv, "CI"} {
				t.Setenv(name, "")
			}
			for _, name := range []string{"XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "GH_CONFIG_DIR", "GLAB_CONFIG_DIR"} {
				t.Setenv(name, "")
				gomega.Expect(os.Unsetenv(name)).To(gomega.Succeed())
			}
		})

		ginkgo.DescribeTable("checks sign-in, writes helpers, uploads keys and undoes both as the invoking user",
			func(ctx ginkgo.SpecContext, keepHome bool) {
				elevate("alice")
				if keepHome {
					ginkgo.GinkgoT().Setenv("HOME", aliceHome)
				}
				writeFile(filepath.Join(aliceHome, "session"), "", 0o600)
				writeFile(filepath.Join(aliceHome, ".gitconfig"), "[credential \"https://"+host+"\"]\n\thelper = cache\n", 0o600)

				success(ctx, "ensure-installed", nil)
				gomega.Expect(success(ctx, "auth-status", nil).Changes).To(gomega.ContainElement(gomega.ContainSubstring("already signed in")))

				helpers := success(ctx, "setup-git", nil)
				gomega.Expect(helpers.Undo).NotTo(gomega.BeEmpty())
				gomega.Expect(read(aliceHome, ".gitconfig")).To(gomega.ContainSubstring("!" + binary + " auth git-credential"))
				success(ctx, "undo", &vcshost.Item{ID: "undo", Undo: &helpers.Undo[0]})
				gomega.Expect(read(aliceHome, ".gitconfig")).To(gomega.And(gomega.ContainSubstring("helper = cache"), gomega.Not(gomega.ContainSubstring("git-credential"))))

				key := success(ctx, "ssh-key", newKey(filepath.Join(aliceHome, "id.pub")))
				gomega.Expect(key.Undo).To(gomega.HaveLen(1))
				success(ctx, "undo", &vcshost.Item{ID: "undo", Undo: &key.Undo[0]})
				gomega.Expect(read(aliceHome, "calls")).To(gomega.ContainSubstring("ssh-key delete 89"))

				gomega.Expect(ranAs()).To(gomega.HaveEach("alice"))
				gomega.Expect(os.ReadDir(rootHome)).To(gomega.BeEmpty())
			},
			ginkgo.Entry("with root's HOME", false),
			ginkgo.Entry("with HOME kept", true),
		)

		ginkgo.It("signs in on the terminal as the invoking user", func(ctx ginkgo.SpecContext) {
			elevate("alice")
			terminal()
			gomega.Expect(success(ctx, "auth", nil).Changes).To(gomega.ContainElement(gomega.ContainSubstring("signed in")))
			gomega.Expect(filepath.Join(aliceHome, "session")).To(gomega.BeAnExistingFile())
			gomega.Expect(ranAs()).To(gomega.HaveEach("alice"))
			gomega.Expect(os.ReadDir(rootHome)).To(gomega.BeEmpty())
		})

		ginkgo.It("never signs in on the terminal when unattended", func(ctx ginkgo.SpecContext) {
			elevate("alice")
			terminal()
			ginkgo.GinkgoT().Setenv(sdk.UnattendedEnv, "1")
			gomega.Expect(success(ctx, "auth", nil).NextStep).To(gomega.ContainSubstring(binary + " auth login"))
			gomega.Expect(filepath.Join(aliceHome, "session")).NotTo(gomega.BeAnExistingFile())
			gomega.Expect(ranAs()).To(gomega.HaveEach("alice"))
		})

		ginkgo.DescribeTable("keeps root's own sign-in and configuration for root",
			func(ctx ginkgo.SpecContext, sudoUser, uid string) {
				rootUID = uid
				elevate(sudoUser)
				success(ctx, "setup-git", nil)
				gomega.Expect(read(rootHome, ".gitconfig")).To(gomega.ContainSubstring(host))
				gomega.Expect(ranAs()).To(gomega.HaveEach("unswitched"))
				gomega.Expect(os.ReadDir(aliceHome)).To(gomega.BeEmpty())
			},
			ginkgo.Entry("without SUDO_USER", "", "0"),
			ginkgo.Entry("when root runs sudo", "root", "0"),
			ginkgo.Entry("when an elevated account has a Windows ID", "", "S-1-5-21-500"),
		)

		ginkgo.It("follows the locations the user chose, but not root's XDG folder", func(ctx ginkgo.SpecContext) {
			elevate("alice")
			t := ginkgo.GinkgoT()
			chosen := filepath.Join(aliceHome, "chosen")
			t.Setenv("GIT_CONFIG_GLOBAL", chosen)
			configDir := "GH_CONFIG_DIR"
			if binary == "glab" {
				configDir = "GLAB_CONFIG_DIR"
			}
			t.Setenv(configDir, filepath.Join(aliceHome, "cli"))
			// The CLI reports the folders it would use.
			writeFile(filepath.Join(filepath.Dir(accounts), binary),
				"#!/bin/sh\necho \"$"+configDir+" ${XDG_CONFIG_HOME:-none}\" > '"+filepath.Join(aliceHome, "folders")+"'\ngit config --global '"+helperKey+"' store\n", 0o700)

			t.Setenv("XDG_CONFIG_HOME", filepath.Join(rootHome, ".config"))
			success(ctx, "auth-status", nil)
			gomega.Expect(read(aliceHome, "folders")).To(gomega.Equal(filepath.Join(aliceHome, "cli") + " none\n"))
			t.Setenv("SUDO_KEEPS", "1")
			success(ctx, "auth-status", nil)
			gomega.Expect(read(aliceHome, "folders")).To(gomega.HaveSuffix(" none\n"), "when sudoers keeps the variable")
			t.Setenv("SUDO_KEEPS", "")
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(aliceHome, "xdg"))
			success(ctx, "auth-status", nil)
			gomega.Expect(read(aliceHome, "folders")).To(gomega.Equal(filepath.Join(aliceHome, "cli") + " " + filepath.Join(aliceHome, "xdg") + "\n"))
			gomega.Expect(read(aliceHome, "chosen")).To(gomega.ContainSubstring("helper = store"))

			// A relative path counts from the caller's directory.
			ginkgo.GinkgoT().Chdir(aliceHome)
			t.Setenv("GIT_CONFIG_GLOBAL", "relative")
			success(ctx, "auth-status", nil)
			gomega.Expect(read(aliceHome, "relative")).To(gomega.ContainSubstring("helper = store"))
		})

		ginkgo.It("keeps a token and proxy settings, but off sudo's command line", func(ctx ginkgo.SpecContext) {
			elevate("alice")
			t := ginkgo.GinkgoT()
			writeFile(filepath.Join(filepath.Dir(accounts), binary),
				"#!/bin/sh\necho \"$GH_TOKEN $HTTPS_PROXY\" > '"+filepath.Join(aliceHome, "kept")+"'\n", 0o700)
			t.Setenv("GH_TOKEN", "off-the-record")
			t.Setenv("HTTPS_PROXY", "https://off-the-record.proxy.test")
			success(ctx, "auth-status", nil)
			gomega.Expect(read(aliceHome, "kept")).To(gomega.Equal("off-the-record https://off-the-record.proxy.test\n"))
		})

		ginkgo.It("reports why a command failed, and a sudo refusal", func(ctx ginkgo.SpecContext) {
			elevate("alice")
			_, err := run(ctx, "ssh-key", &vcshost.Item{Path: filepath.Join(aliceHome, "missing.pub")})
			gomega.Expect(err).To(gomega.MatchError("expected a regular public key file"))
			ginkgo.GinkgoT().Setenv("SUDO_REFUSES", "1")
			_, err = run(ctx, "auth-status", nil)
			gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("sudo authorization failed")))
		})

		ginkgo.It("runs nothing for a dry run", func(ctx ginkgo.SpecContext) {
			elevate("alice")
			for _, command := range []string{"auth", "setup-git", "undo"} {
				_, err := sdktest.RunProvider(ctx, newPlugin(), sdktest.NewRequest(command).DryRun(true).Build())
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
			}
			gomega.Expect(accounts).NotTo(gomega.BeAnExistingFile())
		})
	})
}
