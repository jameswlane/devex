package commands_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("template update", func() {
	var configDir string

	BeforeEach(func() {
		configDir = GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_CONFIG_DIR", configDir)
		workDir := GinkgoT().TempDir()
		DeferCleanup(os.Chdir, mustWorkingDir())
		Expect(os.Chdir(workDir)).To(Succeed())
	})

	run := func(args ...string) (string, error) {
		cmd := commands.NewTemplateCmd(nil, config.CrossPlatformSettings{}, nil)
		cmd.SetArgs(append([]string{"update"}, args...))
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)

		reader, writer, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		stdout := os.Stdout
		os.Stdout = writer
		runErr := cmd.Execute()
		os.Stdout = stdout
		Expect(writer.Close()).To(Succeed())
		output, err := io.ReadAll(reader)
		Expect(err).NotTo(HaveOccurred())
		return string(output), runErr
	}

	It("verifies and records the built-in templates compiled into the binary", func() {
		output, err := run("--all", "--force", "--format", "json")

		Expect(err).NotTo(HaveOccurred())
		var results []templates.TemplateUpdateResult
		Expect(json.Unmarshal([]byte(output), &results)).To(Succeed())
		byID := map[string]templates.TemplateUpdateResult{}
		for _, result := range results {
			byID[result.TemplateID] = result
		}
		Expect(byID).To(HaveKey("backend"))
		Expect(byID["backend"].Success).To(BeTrue())
		Expect(byID["backend"].FilesVerified).To(ContainElement("applications.yaml"))
		Expect(byID["backend"].Message).To(ContainSubstring("no template files were changed"))
		Expect(filepath.Join(configDir, "config", templates.TemplateVersionFile)).To(BeARegularFile())
	})

	It("reports an up-to-date template without claiming a download", func() {
		_, err := run("--all", "--force")
		Expect(err).NotTo(HaveOccurred())

		output, err := run("backend")

		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("devex self-update"))
		Expect(output).NotTo(ContainSubstring("Download"))
	})

	It("fails for a template that is not registered", func() {
		_, err := run("does-not-exist")

		Expect(err).To(MatchError(ContainSubstring("template not found: does-not-exist")))
	})
})

func mustWorkingDir() string {
	wd, err := os.Getwd()
	Expect(err).NotTo(HaveOccurred())
	return wd
}

var _ = Describe("Template validation", func() {
	DescribeTable("shows skipped platform entries in a template plan", func(install bool, format string) {
		file := filepath.Join(GinkgoT().TempDir(), "apps.yaml")
		Expect(os.WriteFile(file, []byte(`metadata: {name: tools, description: Tools, category: test}
applications:
  - name: Typo App
    install: [{provider: apt, platforms: [ubunut], apt: {packages: [example]}}]
  - name: supported
    install: [{provider: script, platforms: [linux, ubunut], script: {options: {command: "echo test"}}}]
`), 0600)).To(Succeed())
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		viper.Reset()
		DeferCleanup(viper.Reset)
		cmd := commands.NewTemplateCmd(nil, config.CrossPlatformSettings{}, nil)
		cmd.SetArgs([]string{"plan", file, "--format", format})
		if install {
			viper.Set("dry-run", true)
			cmd = commands.NewInstallCmdWithPluginProvider(nil, config.CrossPlatformSettings{}, nil)
			cmd.SetArgs([]string{"--template", file, "--format", format, "--non-interactive"})
		}
		var written bytes.Buffer
		cmd.SetOut(&written)
		stdout, err := captureCmdStdout(cmd.Execute)
		Expect(err).NotTo(HaveOccurred())
		out := written.String()
		if format == "json" {
			Expect(stdout).To(BeEmpty())
		}
		if format == "table" {
			Expect(out).To(ContainSubstring(`skipped typo-app: install[0].platforms[0]: unknown platform "ubunut"`))
			Expect(out).NotTo(ContainSubstring("skipped supported:"))
			return
		}
		var plan templates.ExecutionPlan
		Expect(json.Unmarshal([]byte(out), &plan)).To(Succeed(), out)
		Expect(plan.SkippedSteps).To(ConsistOf(And(HaveField("ID", "typo-app"), HaveField("Reason", ContainSubstring("ubunut")))))
		Expect(plan.Steps).To(ContainElement(HaveField("ID", "supported")))
	}, Entry("plan", false, "json"), Entry("install", true, "table"), Entry("install json", true, "json"))

	It("reports an unknown platform even when it leaves the app out", func() {
		file := filepath.Join(GinkgoT().TempDir(), "test.yaml")
		Expect(os.WriteFile(file, []byte(`metadata: {name: example, description: Example, category: test}
applications:
  - name: typo-app
    install: [{provider: apt, platforms: [ubunut], apt: {packages: [example]}}]
`), 0600)).To(Succeed())
		cmd := commands.NewTemplateCmd(nil, config.CrossPlatformSettings{}, nil)
		cmd.SetArgs([]string{"validate", file, "--format", "json"})
		out, err := captureCmdStdout(cmd.Execute)
		Expect(err).NotTo(HaveOccurred())
		var result struct {
			Valid       bool
			Diagnostics []config.Diagnostic
		}
		Expect(json.Unmarshal([]byte(out), &result)).To(Succeed(), out)
		Expect(result.Valid).To(BeTrue())
		Expect(result.Diagnostics).To(ConsistOf(And(HaveField("Severity", config.SeverityWarning), HaveField("Field", "applications[0].install[0].platforms[0]"), HaveField("Message", ContainSubstring("typo-app")))))
	})
})
