package config_test

import (
	"fmt"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("SetupConfigLoader action on_error validation (#1261)", func() {
	writeSetupYAML := func(onError string) string {
		onErrorLine := ""
		if onError != "" {
			onErrorLine = fmt.Sprintf("      on_error: %s\n", onError)
		}
		yaml := fmt.Sprintf(`metadata:
  name: "Test Setup"
  version: "1.0.0"
steps:
  - id: install_tools
    title: "Install Tools"
    type: action
    action:
      type: install
%s`, onErrorLine)
		path := filepath.Join(GinkgoT().TempDir(), "setup.yaml")
		Expect(os.WriteFile(path, []byte(yaml), 0o600)).To(Succeed())
		return path
	}

	DescribeTable("validates action on_error values", func(value string, wantValid bool, wantBehavior types.ErrorBehavior) {
		cfg, err := config.LoadSetupConfig(writeSetupYAML(value))
		if wantValid {
			Expect(err).NotTo(HaveOccurred())
			Expect(cfg.Steps).To(HaveLen(1))
			Expect(cfg.Steps[0].Action.OnError).To(Equal(wantBehavior))
			return
		}

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("install_tools"))
		Expect(err.Error()).To(ContainSubstring(value))
		Expect(err.Error()).To(ContainSubstring("stop"))
		Expect(err.Error()).To(ContainSubstring("continue"))
	},
		Entry("omitted defaults to stop", "", true, types.ErrorBehaviorStop),
		Entry("stop is accepted", "stop", true, types.ErrorBehaviorStop),
		Entry("continue is accepted", "continue", true, types.ErrorBehaviorContinue),
		Entry("retry is rejected", "retry", false, types.ErrorBehavior("")),
		Entry("skip is rejected", "skip", false, types.ErrorBehavior("")),
		Entry("typo is rejected", "contniue", false, types.ErrorBehavior("")),
	)
})
