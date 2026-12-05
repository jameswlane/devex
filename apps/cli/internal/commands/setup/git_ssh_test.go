package setup

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SSH choice in Git setup", func() {
	var model *SetupModel
	BeforeEach(func() {
		model = &SetupModel{step: StepGitConfig, cursor: 2, system: SystemInfo{detectedPlatform: platform.DetectionResult{OS: "linux"}}, git: GitConfiguration{gitFullName: "Jane", gitEmail: "jane@example.com", existingName: "Jane", existingEmail: "jane@example.com"}}
	})
	It("defaults to no SSH work and cycles explicit choices", func() {
		Expect(model.renderSSHPreview()).To(ContainSubstring("skipped"))
		model.handleEnter()
		Expect(model.git.sshMode).To(Equal("existing"))
		model.handleEnter()
		Expect(model.git.sshMode).To(Equal("generate"))
		model.handleEnter()
		Expect(model.git.sshMode).To(BeEmpty())
	})
	It("previews generated paths, lack of passphrase and permissions", func() {
		model.git.sshMode = "generate"
		model.git.sshPath = filepath.Join(GinkgoT().TempDir(), ".ssh", "devex")
		preview := model.renderSSHPreview()
		Expect(preview).To(ContainSubstring("UNENCRYPTED"))
		Expect(preview).To(ContainSubstring(model.git.sshPath + ".pub"))
		Expect(preview).To(ContainSubstring("0600"))
	})
	It("runs only opted-in SSH when identity is unchanged", func() {
		model.git.sshMode = "generate"
		model.git.sshPath = filepath.Join(GinkgoT().TempDir(), ".ssh", "devex")
		executor := &consentExecutor{}
		Expect(model.applyGitConfiguration(context.Background(), executor, "Jane", "jane@example.com")).To(Succeed())
		Expect(executor.calls).To(HaveLen(1))
		Expect(executor.calls[0].Command).To(Equal("ssh"))
		Expect(string(executor.calls[0].Settings)).To(MatchJSON(fmt.Sprintf(`{"mode":"generate","path":%q,"apply":true}`, model.git.sshPath)))
	})
	It("does no SSH work by default", func() {
		executor := &consentExecutor{}
		Expect(model.applyGitConfiguration(context.Background(), executor, "Jane", "jane@example.com")).To(Succeed())
		Expect(executor.calls).To(BeEmpty())
	})
	It("propagates plugin failures and rejects invalid paths before execution", func() {
		model.git.sshMode = "existing"
		model.git.sshPath = "relative"
		executor := &consentExecutor{fail: errors.New("key unreadable")}
		Expect(model.applyGitConfiguration(context.Background(), executor, "Jane", "jane@example.com")).NotTo(Succeed())
		Expect(executor.calls).To(BeEmpty())
		model.git.sshPath = filepath.Join(GinkgoT().TempDir(), ".ssh", "devex")
		Expect(model.applyGitConfiguration(context.Background(), executor, "Jane", "jane@example.com")).To(MatchError(ContainSubstring("key unreadable")))
	})
})
