//go:build e2e

package e2enative_test

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	scoopApp    = "native-mcrcon"
	gamesBucket = "https://github.com/ScoopInstaller/Games"
)

func scoopConfig() string {
	return filepath.Join(host.work, "native", "scoop.yaml")
}

func scoopInstallArgs() []string {
	return []string{"install", scoopApp, "--non-interactive", "--config", scoopConfig()}
}

func expectNoScoopApp() {
	GinkgoHelper()
	for _, root := range []string{host.home, os.Getenv("ProgramData")} {
		Expect(filepath.Join(root, "scoop", "shims", "mcrcon.exe")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(root, "scoop", "apps", "mcrcon")).NotTo(BeADirectory())
	}
}

// The normal suite runs elevated, before Scoop is installed on the runner.
var _ = It("defers Scoop installs to a regular terminal on the elevated runner", func() {
	Expect(sdk.NewPrivilegeResolver().Elevated).To(BeTrue())
	expectNoScoopApp()
	out, err := host.run(host.binary, scoopInstallArgs()...)
	Expect(err).To(MatchError(ContainSubstring("exit status 3")))
	Expect(out).To(ContainSubstring("regular terminal: " + scoopApp))
	expectNoScoopApp()
	Expect(filepath.Join(host.home, "scoop", "buckets", "games")).NotTo(BeADirectory())
})

// Keep the timestamps from Scoop so a reinstall of the very same version is
// still a change. Run the shim directly to rule out a copy elsewhere on PATH.
type scoopExport struct {
	Buckets []struct{ Name, Source, Updated string }
	Apps    []struct{ Name, Source, Version, Updated string }
}

func exportScoop() scoopExport {
	GinkgoHelper()
	out, err := host.run(filepath.Join(host.home, "scoop", "shims", "scoop.cmd"), "export")
	Expect(err).NotTo(HaveOccurred())
	var state scoopExport
	Expect(json.Unmarshal([]byte(out), &state)).To(Succeed())
	Expect(state.Buckets).To(ContainElement(HaveField("Name", "main")))
	Expect(state.Apps).NotTo(BeNil())
	return state
}

var _ = Describe("Scoop in a standard Windows account", Ordered, Label("scoop"), func() {
	var installed scoopExport

	BeforeAll(func() {
		Expect(sdk.NewPrivilegeResolver().Elevated).To(BeFalse())
		// --config selects the applications. The provider reads its settings
		// from the user's config/plugins.yaml even on the first dry run.
		settings, err := fs.ReadFile(os.DirFS(host.work), "native/scoop-plugins.yaml")
		Expect(err).NotTo(HaveOccurred())
		dir := filepath.Join(host.dirs.Config, "config")
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "plugins.yaml"), settings, 0o600)).To(Succeed())
	})

	It("previews the bucket and package without adding either", func() {
		before := exportScoop()
		Expect(before.Apps).NotTo(ContainElement(HaveField("Name", "mcrcon")))
		Expect(before.Buckets).NotTo(ContainElement(HaveField("Name", "games")))
		expectNoScoopApp()

		out := host.devex(append(scoopInstallArgs(), "--dry-run", "--format", "json")...)
		var plan struct {
			Apps []struct {
				Name    string
				Changes []sdk.PlannedAction
			}
		}
		Expect(json.Unmarshal([]byte(out), &plan)).To(Succeed())
		Expect(plan.Apps).To(HaveLen(1))
		Expect(plan.Apps[0].Name).To(Equal(scoopApp))
		Expect(plan.Apps[0].Changes).To(ContainElement(And(
			HaveField("Kind", sdk.ActionRepository), HaveField("Scope", sdk.ScopeUser),
			HaveField("Detail", "bucket games"), HaveField("Target", gamesBucket))))
		Expect(host.devex(append(scoopInstallArgs(), "--dry-run")...)).To(ContainSubstring("Would use bucket games: " + gamesBucket))
		Expect(plan.Apps[0].Changes).To(ContainElement(And(
			HaveField("Kind", sdk.ActionPackage), HaveField("Scope", sdk.ScopeUser), HaveField("Target", "games/mcrcon"))))
		Expect(exportScoop()).To(Equal(before))
		expectNoScoopApp()
	})

	It("adds games and runs the command installed from that bucket", func() {
		host.devex(scoopInstallArgs()...)
		installed = exportScoop()
		Expect(installed.Buckets).To(ContainElement(HaveField("Name", "games")))
		Expect(installed.Apps).To(HaveLen(1))
		app := installed.Apps[0]
		Expect(app.Name).To(Equal("mcrcon"))
		Expect(app.Source).To(Equal("games"))
		Expect(app.Version).NotTo(BeEmpty())
		out, err := host.run(filepath.Join(host.home, "scoop", "shims", "mcrcon.exe"), "-v")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(HavePrefix("mcrcon " + app.Version))
	})

	It("leaves the package and buckets unchanged on a second install", func() {
		host.devex(scoopInstallArgs()...)
		Expect(exportScoop()).To(Equal(installed))
	})

	It("removes the package and its shim", func() {
		host.devex("uninstall", "--app", scoopApp, "--force", "--config", scoopConfig())
		Expect(exportScoop().Apps).NotTo(ContainElement(HaveField("Name", "mcrcon")))
		expectNoScoopApp()
	})

	It("refuses a system install without changing Scoop", func() {
		before := exportScoop()
		config, err := fs.ReadFile(os.DirFS(host.work), "native/scoop.yaml")
		Expect(err).NotTo(HaveOccurred())
		system := bytes.Replace(config, []byte("scope: user"), []byte("scope: system"), 1)
		Expect(system).NotTo(Equal(config))
		Expect(os.WriteFile(scoopConfig(), system, 0o600)).To(Succeed())
		_, err = host.run(host.binary, scoopInstallArgs()...)
		Expect(err).To(MatchError(And(ContainSubstring("exit status 1"), ContainSubstring("Scoop global/system scope is not supported"))))
		Expect(exportScoop()).To(Equal(before))
		expectNoScoopApp()
	})
})
