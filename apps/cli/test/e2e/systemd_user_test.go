//go:build e2e

package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("systemd_user without a user systemd (#848)", Label("roundtrip"), func() {
	It("says so and doesn't count the install as a success", func() {
		if exec.Command("systemctl", "--user", "show", "--property=Version").Run() == nil {
			Skip("this machine has a user systemd")
		}
		home := sandbox.isolatedHome()
		config := filepath.Join(sandbox.paths(home, nil).Config, "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(config), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(home, "demo.service"), []byte("[Service]\nExecStart=/bin/true\n[Install]\nWantedBy=default.target\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(config, []byte(`applications:
  - name: unit-demo
    description: Only a unit
    category: Utilities
    install:
      - provider: script
        platforms: [linux]
        script: {options: {command: "true", uninstall_command: "true"}}
    hooks:
      post_install:
        - systemd_user: {unit: demo.service, source: ~/demo.service}
`), 0o600)).To(Succeed())

		const reason = "systemd user unit demo.service: no user systemd is running here"
		output, err := sandbox.run(home, sandbox.binary, time.Minute, nil, "install", "unit-demo", "--non-interactive", "--dry-run")
		Expect(err).NotTo(HaveOccurred(), "%s", output)
		Expect(output).To(ContainSubstring("Post-install systemd_user demo.service would fail: " + reason))
		output, err = sandbox.run(home, sandbox.binary, time.Minute, nil, "install", "unit-demo", "--non-interactive")
		Expect(err).To(HaveOccurred(), "%s", output)
		Expect(output).To(And(ContainSubstring(reason), ContainSubstring("installed 0 of 1 applications")))
		Expect(filepath.Join(home, ".config/systemd")).NotTo(BeADirectory())
	})
})
