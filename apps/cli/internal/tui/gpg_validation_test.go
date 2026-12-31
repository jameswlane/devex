package tui

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/security"
)

var _ = Describe("GPG Key Command Validation", func() {
	// Use permissive security level for tests that expect permissive behavior
	validate := func(command string) error {
		return security.NewCommandValidator(security.SecurityLevelPermissive).ValidateCommand(command)
	}
	allow := func(command string) { Expect(validate(command)).To(Succeed()) }

	DescribeTable("Safe GPG key installation commands", allow,
		Entry("should allow curl with apt-key add", "curl -fsSL https://example.com/key.asc | sudo apt-key add -"),
		Entry("should allow wget with apt-key add", "wget -qO- https://example.com/key.asc | sudo apt-key add -"),
		Entry("should allow curl with gpg dearmor", "curl -fsSL https://example.com/key.asc | gpg --dearmor -o /etc/apt/keyrings/key.gpg"),
		Entry("should allow wget with gpg dearmor", "wget -qO- https://example.com/key.asc | gpg --dearmor -o /etc/apt/keyrings/key.gpg"),
	)

	DescribeTable("Safe bash -c system information commands", allow,
		Entry("should allow bash -c with os-release (single quotes)", "bash -c '. /etc/os-release && echo $VERSION_CODENAME'"),
		Entry("should allow bash -c with os-release (double quotes)", `bash -c ". /etc/os-release && echo $VERSION_CODENAME"`),
		Entry("should allow bash -c with UBUNTU_CODENAME", "bash -c '. /etc/os-release && echo $UBUNTU_CODENAME'"),
	)

	DescribeTable("Permissive validation approach", allow,
		Entry("should allow curl piping to shell under permissive approach", "curl -fsSL https://example.com/script.sh | bash"),
		Entry("should allow wget piping to shell under permissive approach", "wget -qO- https://example.com/script.sh | sh"),
		Entry("should allow pipes with safe commands", "echo data | bash -c 'rm -rf /tmp/test'"),
		Entry("should allow pipes writing to user filesystem", "echo content | bash -c 'cat > /tmp/output'"),
		Entry("should allow bash -c commands under permissive approach", "bash -c 'curl -fsSL https://example.com/script.sh | sh'"),
	)

	It("should only block truly dangerous operations", func() {
		// This should still be blocked because it targets system root
		Expect(validate("bash -c 'export PATH=$PATH && rm -rf /'")).To(HaveOccurred())
	})

	DescribeTable("Mise language installation commands", allow,
		Entry("should allow mise PATH setup and use command (single quotes)", `bash -c 'export PATH="$HOME/.local/bin:$PATH" && if command -v mise >/dev/null 2>&1; then mise use --global go@latest; else echo "mise not found in PATH"; exit 1; fi'`),
		Entry("should allow mise PATH setup and install command (single quotes)", `bash -c 'export PATH="$HOME/.local/bin:$PATH" && mise install python@latest'`),
		Entry("should allow mise uninstall command (single quotes)", `bash -c 'export PATH="$HOME/.local/bin:$PATH" && mise uninstall node@18'`),
		Entry("should allow mise conditional installation (double quotes)", `bash -c "export PATH=\"$HOME/.local/bin:$PATH\" && if command -v mise >/dev/null 2>&1; then mise use --global ruby@latest; fi"`),
		Entry("should allow mise PATH with conditional check", `bash -c 'export PATH="$HOME/.local/bin:$PATH" && if command -v mise >/dev/null 2>&1; then mise install java@latest; else echo "mise not found"; exit 1; fi'`),
	)

	// The commands that failed for Eza, GitHub CLI, Mise and Ulauncher.
	DescribeTable("Specific failing apps from log", allow,
		Entry("should allow Eza GPG key command", "curl -fsSL https://raw.githubusercontent.com/eza-community/eza/main/deb.asc | sudo apt-key add -"),
		Entry("should allow GitHub CLI GPG key command", "curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg | sudo apt-key add -"),
		Entry("should allow Mise GPG key command", "curl -fsSL https://mise.jdx.dev/gpg-key.pub | sudo apt-key add -"),
		Entry("should allow Ulauncher GPG key command", "curl -fsSL http://keyserver.ubuntu.com/pks/lookup?op=get&search=0xfaf1020699503176 | sudo apt-key add -"),
	)
})
