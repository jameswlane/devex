package setup

import (
	"github.com/jameswlane/devex/apps/cli/internal/agentapply"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Setup in a fresh home", func() {
	It("replaces who you are in free-form Git settings", func() {
		settings := types.GitSettings{
			"user.name": "Real", "User.Email": "real@example.net", "user.signingKey": "REAL", "committer.email": "real@example.net",
			"credential.https://example.com.username": "real", "sendemail.from": "real@example.net",
			"core.editor": "vim", "remote.origin.name": "kept",
		}
		Expect(withoutIdentity(settings)).To(Equal(types.GitSettings{
			"user.name": exampleName, "User.Email": exampleEmail, "user.signingKey": "example", "committer.email": exampleEmail,
			"credential.https://example.com.username": "example", "sendemail.from": exampleEmail,
			"core.editor": "vim", "remote.origin.name": "kept",
		}))
		Expect(settings).To(HaveKeyWithValue("user.name", "Real"))
	})

	It("sets up only coding agents that can be configured, and checks what was written", func() {
		home := GinkgoT().TempDir()
		settings := config.CrossPlatformSettings{HomeDir: home}
		m := SetupModel{settings: settings}
		m.selections.selectedAIAgents = map[string]bool{}
		for _, name := range []string{"Claude Code", "Ollama"} {
			m.system.aiAgentApps = append(m.system.aiAgentApps, types.CrossPlatformApp{Name: name})
			m.selections.selectedAIAgents[name] = true
		}
		local := m.localSetup(false)
		Expect(local.Agents).To(Equal([]string{"Claude Code"}))
		installed := map[string]bool{"Claude Code": true, "Ollama": true}
		Expect(local.AgentsConfigured(settings, installed)).To(BeFalse())
		id, _ := agentapply.HarnessIDForCatalogApp("Claude Code")
		_, _, err := agentapply.WriteDefaultAgentsYAMLIfMissing(settings.GetUserConfigDir(), []string{id}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(local.AgentsConfigured(settings, installed)).To(BeTrue())
		Expect(local.AgentsConfigured(settings, nil)).To(BeFalse())
	})
})
