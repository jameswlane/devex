package commands

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

func captureStderr(fn func()) string {
	GinkgoHelper()

	oldStderr := os.Stderr
	readPipe, writePipe, err := os.Pipe()
	Expect(err).NotTo(HaveOccurred())
	os.Stderr = writePipe

	defer func() {
		os.Stderr = oldStderr
	}()

	fn()

	os.Stderr = oldStderr
	Expect(writePipe.Close()).To(Succeed())
	output, err := io.ReadAll(readPipe)
	Expect(err).NotTo(HaveOccurred())
	return string(output)
}

var _ = Describe("Template install with on_error: continue (#702)", func() {
	It("warns on stderr, records a succeeded run, and lets remove --run latest clean up recorded resources", func() {
		tempDir := GinkgoT().TempDir()
		homeDir := filepath.Join(tempDir, "home")
		Expect(os.MkdirAll(homeDir, 0o755)).To(Succeed())
		dbPath := filepath.Join(tempDir, "state.db")
		targetFile := filepath.Join(tempDir, "managed.txt")

		shellAction := &templates.TemplateShellAction{Command: "false"}
		if runtime.GOOS == "windows" {
			shellAction = &templates.TemplateShellAction{Command: "cmd", Args: []string{"/c", "exit 1"}}
		}
		spec := templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "continue-e2e",
			Name:          "Continue E2E",
			Version:       "1.0.0",
			Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
				templates.LifecycleInstall: {
					{
						ID:    "write-file",
						Order: 10,
						File: &templates.TemplateFileAction{
							Operation:   "write",
							Destination: targetFile,
							Content:     "managed content",
						},
						Resources: []templates.TemplateResource{
							{Type: "file", Name: "managed-file", ExternalID: targetFile},
						},
					},
					{
						ID:      "optional-step",
						Order:   20,
						OnError: string(templates.ErrorPolicyContinue),
						Shell:   shellAction,
					},
				},
				templates.LifecycleRemove: {
					{
						ID:    "remove-file",
						Order: 10,
						If:    `has_resource("write-file")`,
						File: &templates.TemplateFileAction{
							Operation:   "remove",
							Destination: "{{ resource.write-file.external_id }}",
						},
					},
				},
			},
		}
		data, err := yaml.Marshal(spec)
		Expect(err).NotTo(HaveOccurred())
		templatePath := filepath.Join(tempDir, "template.yaml")
		Expect(os.WriteFile(templatePath, data, 0o600)).To(Succeed())

		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv(state.DBPathEnvVar, dbPath)
		viper.Reset()
		DeferCleanup(viper.Reset)
		Expect(viper.BindEnv(state.DBPathConfigKey, state.DBPathEnvVar)).To(Succeed())

		templateResolverTestMu.Lock()
		DeferCleanup(templateResolverTestMu.Unlock)
		fakePlugin := &templateCommandFakePluginExecutor{}
		oldInstallResolver := templateInstallPluginExecutorResolver
		oldLifecycleResolver := templatePluginExecutorResolver
		templateInstallPluginExecutorResolver = func(_ pluginBootstrapProvider, _ bool) (templateexec.PluginExecutor, error) {
			return fakePlugin, nil
		}
		templatePluginExecutorResolver = func(_ pluginBootstrapProvider) (templateexec.PluginExecutor, error) {
			return fakePlugin, nil
		}
		DeferCleanup(func() {
			templateInstallPluginExecutorResolver = oldInstallResolver
			templatePluginExecutorResolver = oldLifecycleResolver
		})

		var installErr error
		stderr := captureStderr(func() {
			installErr = executeTemplateInstall(context.Background(), templatePath, templateInstallOptions{
				NonInteractive: true,
			}, config.CrossPlatformSettings{}, nil)
		})
		Expect(installErr).NotTo(HaveOccurred())
		Expect(stderr).To(ContainSubstring(`Warning: step "optional-step" failed, continuing because of on_error: continue:`))
		Expect(targetFile).To(BeAnExistingFile())

		err = executeTemplateLifecycle(context.Background(), templatePath, templates.LifecycleRemove, templateLifecycleOptions{
			NonInteractive: true,
			Run:            "latest",
		}, config.CrossPlatformSettings{}, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(targetFile).NotTo(BeAnExistingFile())

		store, err := state.OpenBoltStore(dbPath, 0o600)
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		runs, err := store.ListRuns(context.Background(), state.RunFilter{
			TemplateID: "continue-e2e",
			Action:     templates.LifecycleInstall,
			Status:     state.RunStatusSucceeded,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].Error).NotTo(BeEmpty())
		resources, err := store.ListResourcesByRun(context.Background(), runs[0].ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(resources).To(HaveLen(1))
		Expect(resources[0].CurrentState).To(Equal(state.ResourceStateRemoved))
	})
})
