package configcatalog_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configcatalog"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

func TestConfigCatalog(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Shipped configuration catalog")
}

// Providers come from plugin manifests; specs read the repository's own
// (packages/*/metadata.yaml), never a registry cache or the network.
var _ = BeforeEach(func() {
	DeferCleanup(testhelper.PinFirstPartyProviders())
})

var _ = Describe("Shipped configuration validation", func() {
	var root string
	write := func(path, text string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(text), 0600)).To(Succeed())
	}
	BeforeEach(func() {
		root = GinkgoT().TempDir()
		Expect(os.MkdirAll(filepath.Join(root, "assets/templates"), 0750)).To(Succeed())
		write(filepath.Join(root, "config/applications/tools/editor.yaml"), "name: editor\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [editor]\n")
	})
	errors := func() []config.Diagnostic {
		ds, err := configcatalog.Validate(context.Background(), root)
		Expect(err).NotTo(HaveOccurred())
		var result []config.Diagnostic
		for _, d := range ds {
			if d.Severity == config.SeverityError {
				result = append(result, d)
			}
		}
		return result
	}
	It("validates the complete repository catalog through runtime entry points", func() {
		root = filepath.Join("..", "..")
		Expect(errors()).To(BeEmpty())
	})
	It("does not require the compilers Build Essential installs", func() {
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", "build-essential.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		Expect(app.SystemRequirements.RequiredCommands).NotTo(ContainElement(BeElementOf("make", "gcc")))
		for _, opt := range app.Install {
			Expect(opt.SystemRequirements.RequiredCommands).NotTo(ContainElement(BeElementOf("make", "gcc")))
		}
	})
	It("installs every shipped Windows entry through a method that has a plugin (#813)", func() {
		var unsupported []string
		catalog := filepath.Join("..", "..", "config", "applications")
		winPlatform := platform.DetectionResult{OS: "windows", Distribution: "windows", Version: "11", Architecture: "amd64"}
		Expect(filepath.WalkDir(catalog, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var app types.CrossPlatformApp
			if err := yaml.Unmarshal(data, &app); err != nil {
				return err
			}
			if opt, ok := app.SelectedOptionForPlatform("windows", winPlatform); ok && opt.Provider != "" && config.ClassifyInstallMethod(opt.Provider) != config.MethodSupported {
				unsupported = append(unsupported, filepath.Base(path)+": "+opt.Provider)
			}
			return nil
		})).To(Succeed())
		Expect(unsupported).To(BeEmpty())

		data, err := os.ReadFile(filepath.Join(catalog, "development", "lazydocker.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var lazydocker types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &lazydocker)).To(Succeed())
		winOpt, ok := lazydocker.SelectedOptionForPlatform("windows", winPlatform)
		Expect(ok).To(BeTrue())
		request, err := winOpt.ResolvePackages()
		Expect(err).NotTo(HaveOccurred())
		Expect(winOpt.Provider).To(Equal("winget"))
		Expect(request.Packages).To(Equal([]string{"JesseDuffield.Lazydocker"}))
		Expect(request.Options).To(Equal([]string{"--scope=user"}))
	})
	It("runs DNF and YUM transactions unattended and repository queries without elevation", func() {
		// Unattended installs close stdin, so a dnf/yum transaction without
		// --assumeyes aborts, and a user-scope hook cannot write system state.
		uses := regexp.MustCompile(`\b(dnf|yum|yum-config-manager)\b`)
		repolist := regexp.MustCompile(`\b(dnf|yum)\s+(?:-q\s+)?repolist\s+--enabled\b`)
		transaction := regexp.MustCompile(`\b(dnf|yum)\s+(?:-\S+\s+)*(install|remove|erase|upgrade|update|groupinstall|copr\s+enable|module\s+(?:install|enable))\b`)
		assumeYes := regexp.MustCompile(`(^|\s)(-y|--assumeyes)(\s|$)`)
		segment := regexp.MustCompile(`[;&|\n]+`)
		var hooks int
		var problems []string
		checkHooks := func(file string, h types.Hooks) {
			for _, hook := range append(append([]types.InstallCommand{}, h.PreInstall...), h.PostInstall...) {
				if !uses.MatchString(hook.Shell) {
					continue
				}
				hooks++
				scope := "system"
				// A hook that also changes packages still needs system scope.
				if !uses.MatchString(repolist.ReplaceAllString(hook.Shell, "")) {
					scope = "user"
				}
				if hook.Scope != scope || strings.Contains(hook.Shell, "sudo") {
					problems = append(problems, file+": needs scope: "+scope+" without sudo: "+hook.Shell)
				}
				for _, part := range segment.Split(hook.Shell, -1) {
					if transaction.MatchString(part) && !assumeYes.MatchString(part) {
						problems = append(problems, file+": needs -y: "+strings.TrimSpace(part))
					}
				}
			}
		}
		catalog := filepath.Join("..", "..", "config", "applications")
		Expect(filepath.WalkDir(catalog, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var app types.CrossPlatformApp
			if err := yaml.Unmarshal(data, &app); err != nil {
				return err
			}
			checkHooks(filepath.Base(path), app.Hooks)
			for _, opt := range app.Install {
				checkHooks(filepath.Base(path), opt.Hooks)
			}
			return nil
		})).To(Succeed())
		Expect(hooks).To(BeNumerically(">", 0))
		Expect(problems).To(BeEmpty())
	})
	It("accepts valid catalogs without creating user files", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		Expect(errors()).To(BeEmpty())
		entries, err := os.ReadDir(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
	It("reports a missing asset with its file and field, then accepts the supplied asset", func() {
		path := filepath.Join(root, "config/applications/tools/editor.yaml")
		write(path, "name: editor\nconfig_files:\n  - source: ~/.local/share/devex/assets/defaults/editor/init.vim\n    destination: ~/.config/editor/init.vim\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [editor]\n")
		Expect(errors()).To(ContainElement(And(HaveField("File", path), HaveField("Field", "config_files[0].source"), HaveField("Message", ContainSubstring("missing")))))
		write(filepath.Join(root, "assets/defaults/editor/init.vim"), "set number")
		Expect(errors()).To(BeEmpty())
	})
	It("rejects unsupported declared providers in install options", func() {
		path := filepath.Join(root, "config/applications/tools/editor.yaml")
		write(path, "name: editor\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [editor]\n  - provider: appt\n    platforms: [linux]\n    appt:\n      packages: [editor]\n")
		Expect(errors()).To(ContainElement(And(HaveField("File", path), HaveField("Field", ContainSubstring("install[1].provider")))))
	})
	It("rejects malformed YAML even in auxiliary template configuration", func() {
		path := filepath.Join(root, "assets/templates/backend/environment.yaml")
		write(path, "languages: [")
		Expect(errors()).To(ContainElement(HaveField("File", path)))
	})
	It("rejects a category spelled differently from an existing one", func() {
		write(filepath.Join(root, "config/applications/tools/a.yaml"), "name: a\ncategory: Utilities\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [a]\n")
		path := filepath.Join(root, "config/applications/tools/b.yaml")
		write(path, "name: b\ncategory: utility\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [b]\n")
		Expect(errors()).To(ContainElement(And(HaveField("File", path), HaveField("Field", "category"), HaveField("Message", ContainSubstring(`"utility" duplicates "Utilities"`)))))
		write(path, "name: b\ncategory: \" Utilities \"\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [b]\n")
		Expect(errors()).To(ContainElement(HaveField("Message", ContainSubstring(`" Utilities " duplicates "Utilities"`))))
		write(path, "name: b\ncategory: Utilities\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [b]\n")
		Expect(errors()).To(BeEmpty())
	})
	It("rejects unknown application schema fields", func() {
		write(filepath.Join(root, "config/applications/tools/editor.yaml"), "name: editor\ninstall:\n  - provider: apt\n    platforms: [linux]\n    typo: true\n    apt:\n      packages: [editor]\n")
		Expect(errors()).To(ContainElement(HaveField("Message", ContainSubstring("typo"))))
	})
	It("rejects missing template manifest files", func() {
		path := filepath.Join(root, "assets/templates/backend/manifest.yaml")
		write(path, "id: backend\nname: Backend\nversion: 1.0.0\ndescription: Backend\nfiles: [applications.yaml, environment.yaml]\n")
		write(filepath.Join(filepath.Dir(path), "applications.yaml"), "applications: []\n")
		Expect(errors()).To(ContainElement(And(HaveField("Field", "files[1]"), HaveField("Message", ContainSubstring("environment.yaml")))))
	})
	It("rejects unknown catalog references in templates", func() {
		write(filepath.Join(root, "assets/templates/broken.yaml"), "metadata:\n  name: broken\n  description: Broken\n  category: development\napplications:\n  - name: nonexistent\n")
		Expect(errors()).To(ContainElement(HaveField("Message", ContainSubstring("unknown catalog application: nonexistent"))))
	})
	It("rejects unsupported template installers", func() {
		write(filepath.Join(root, "assets/templates/broken.yaml"), "metadata:\n  name: broken\n  description: Broken\n  category: development\napplications:\n  - name: editor\n    description: Editor\n    category: development\n    install:\n      - provider: appt\n        appt:\n          packages: [editor]\n")
		Expect(errors()).To(ContainElement(HaveField("Message", ContainSubstring("unsupported provider: appt"))))
	})
	It("rejects escaping manifest references", func() {
		write(filepath.Join(root, "config/templates/backend/manifest.yaml"), "id: backend\nname: Backend\nversion: 1.0.0\ndescription: Backend\nfiles: [../../../outside.yaml]\n")
		Expect(errors()).To(ContainElement(HaveField("Message", ContainSubstring("escapes shipped tree"))))
	})
	It("does not confuse native package dependencies with dangling app references", func() {
		write(filepath.Join(root, "config/applications/tools/editor.yaml"), "name: editor\ndepends_on: [native-dev-package]\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [editor]\n")
		Expect(errors()).To(BeEmpty())
	})
	It("rejects unknown template schema fields", func() {
		write(filepath.Join(root, "assets/templates/broken.yaml"), "metadata:\n  name: broken\n  description: Broken\n  category: development\ntypo: true\n")
		Expect(errors()).To(ContainElement(HaveField("Message", ContainSubstring("field typo not found"))))
	})
	It("rejects additional YAML documents", func() {
		write(filepath.Join(root, "config/extra.yaml"), "name: first\n---\nname: hidden\n")
		Expect(errors()).To(ContainElement(HaveField("Message", ContainSubstring("exactly one YAML document"))))
	})
	It("checks asset references behind aliases", func() {
		write(filepath.Join(root, "config/extra.yaml"), "shared: &files\n  - source: ~/.local/share/devex/assets/absent.txt\n    destination: ~/.config/absent.txt\nconfig_files: *files\n")
		Expect(errors()).To(ContainElement(HaveField("Field", "config_files[0].source")))
	})

	It("honors cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := configcatalog.Validate(ctx, root)
		Expect(err).To(MatchError(context.Canceled))
	})
})
