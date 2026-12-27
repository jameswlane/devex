package commands_test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
)

var _ = Describe("amux catalog hooks", func() {
	for _, goos := range []string{"linux", "darwin"} {
		Context("on "+goos, func() {
			var sandbox *hookSandbox
			var install, rev string

			BeforeEach(func() {
				opt, ok := loadShippedApp("applications/ai-agents/amux.yaml").SelectedOptionForPlatform(goos, platform.DetectionResult{OS: goos, Architecture: "amd64"})
				Expect(ok).To(BeTrue())
				Expect(opt.Hooks.PostInstall).To(HaveLen(1))
				install, rev = opt.Hooks.PostInstall[0].Shell, opt.HookVersion()
				if _, err := exec.LookPath("git"); err != nil {
					Skip("git is not available")
				}
				sandbox = newHookSandbox()
				realGit, err := exec.LookPath("git")
				Expect(err).NotTo(HaveOccurred())
				stubs := map[string]string{
					"tmux": "exit 0\n",
					// fetch makes a commit instead of downloading one, and checkout
					// records which revision the checkout is at.
					"git": `case " $* " in
*" fetch "*) exit 0 ;;
*" rev-parse "*) cat "$2/.at" 2>/dev/null; exit ;;
*" checkout "*) for r; do :; done; echo "$r" > "$2/.at"; exit ;;
esac
exec ` + realGit + ` "$@"
`,
					"cargo": `[ ! -e "$HOME/fail-build" ] || exit 101
mkdir -p "$CARGO_TARGET_DIR/release"
for b in amux-server amux-rs; do
  printf '#!/bin/sh\necho %s\n' "$(cat "$HOME/.local/share/amux/.at")" > "$CARGO_TARGET_DIR/release/$b"
done
`,
				}
				for name, body := range stubs {
					Expect(os.WriteFile(filepath.Join(sandbox.bin, name), []byte("#!/bin/sh\n"+body), 0o755)).To(Succeed()) //nolint:gosec // test stubs must be executable
				}
			})

			versions := func() []string {
				found := make([]string, 0, 2)
				for _, name := range []string{"amux-server-rs", "amux-rs"} {
					cmd := exec.CommandContext(context.Background(), sandbox.path("home/.local/bin/"+name))
					cmd.Env = append(os.Environ(), "HOME="+sandbox.path("home"))
					out, err := cmd.CombinedOutput()
					Expect(err).NotTo(HaveOccurred(), string(out))
					found = append(found, strings.TrimSpace(string(out)))
				}
				return found
			}

			It("upgrades its own checkout, and keeps the old build when the new one fails", func() {
				old := strings.ReplaceAll(install, rev, "older-revision")
				Expect(old).NotTo(Equal(install))
				out, err := sandbox.run(old)
				Expect(err).NotTo(HaveOccurred(), out)
				Expect(versions()).To(Equal([]string{"older-revision", "older-revision"}))

				Expect(os.WriteFile(sandbox.path("home/fail-build"), nil, 0o600)).To(Succeed())
				out, err = sandbox.run(install)
				Expect(err).To(HaveOccurred(), out)
				Expect(versions()).To(Equal([]string{"older-revision", "older-revision"}))
				Expect(os.ReadFile(sandbox.path("home/.local/share/amux/.at"))).To(Equal([]byte("older-revision\n")))

				Expect(os.Remove(sandbox.path("home/fail-build"))).To(Succeed())
				out, err = sandbox.run(install)
				Expect(err).NotTo(HaveOccurred(), out)
				Expect(versions()).To(Equal([]string{rev, rev}))
				for _, pattern := range []string{"var/tmp/*", "home/.local/bin/.amux*", "home/.local/share/amux/.devex/*.new"} {
					Expect(filepath.Glob(sandbox.path(pattern))).To(BeEmpty())
				}
			})

			DescribeTable("refuses an amux that DevEx did not install", func(path string) {
				mine := sandbox.path(path)
				Expect(os.MkdirAll(filepath.Dir(mine), 0o755)).To(Succeed())
				Expect(os.WriteFile(mine, []byte("mine"), 0o600)).To(Succeed())
				out, err := sandbox.run(install)
				Expect(err).To(HaveOccurred())
				Expect(out).To(ContainSubstring("was not installed by DevEx"))
				Expect(os.ReadFile(mine)).To(Equal([]byte("mine")))
			},
				Entry("a checkout", "home/.local/share/amux/src/main.rs"),
				Entry("a server binary", "home/.local/bin/amux-server-rs"),
				Entry("a command-line binary", "home/.local/bin/amux-rs"),
			)
		})
	}
})

var _ = Describe("Shipped hook versions", func() {
	It("names a version the hooks install, so bumping one without the other fails here", func() {
		declared := map[string]int{}
		Expect(filepath.WalkDir(filepath.Join("..", "..", "config", "applications"), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return err
			}
			rel, err := filepath.Rel(filepath.Join("..", "..", "config"), path)
			Expect(err).NotTo(HaveOccurred())
			app := loadShippedApp(filepath.ToSlash(rel))
			for _, opt := range app.Install {
				if !opt.IsHookDrivenCurlpipe() || opt.HookVersion() == "" {
					continue
				}
				declared[app.Name]++
				var hooks strings.Builder
				for _, hook := range append(opt.Hooks.PreInstall, opt.Hooks.PostInstall...) {
					hooks.WriteString(hook.Shell)
				}
				Expect(hooks.String()).To(ContainSubstring(opt.HookVersion()), path)
			}
			return nil
		})).To(Succeed())
		Expect(declared).To(Equal(map[string]int{"Antigravity": 1, "amux": 2}))
	})
})
