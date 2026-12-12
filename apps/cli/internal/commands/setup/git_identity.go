package setup

import (
	"context"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/log"
)

var readGlobalGitIdentity = gitplugin.ReadIdentity

// loadExistingGitIdentity reads the global git identity once and pre-fills the
// Git Configuration fields that the user has not typed into yet.
func (m *SetupModel) loadExistingGitIdentity() {
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	m.loadGitIdentity(ctx)
}

func (m *SetupModel) loadGitIdentity(ctx context.Context) {
	if m.git.identityLoaded {
		return
	}
	m.git.identityLoaded = true
	identity, err := readGlobalGitIdentity(ctx)
	if err != nil {
		log.Warn("Cannot prefill Git identity", "error", err)
		m.git.identityUnknown = true
	}
	m.git.existingName, m.git.existingEmail = strings.TrimSpace(identity.Name), strings.TrimSpace(identity.Email)
	if m.git.gitFullName == "" {
		m.git.gitFullName = m.git.existingName
	}
	if m.git.gitEmail == "" {
		m.git.gitEmail = m.git.existingEmail
	}
	if !m.git.automated {
		m.fillGitDefaults()
	}
}

func (m *SetupModel) fillGitDefaults() {
	for _, cfg := range m.settings.Dotfiles.Git {
		if m.git.gitFullName == "" {
			m.git.gitFullName = strings.TrimSpace(cfg.Name)
		}
		if m.git.gitEmail == "" {
			m.git.gitEmail = strings.TrimSpace(cfg.Email)
		}
	}
}

// hasCompleteExistingIdentity reports whether git already has a usable global
// name and email, so setup can skip asking for them.
func (m *SetupModel) hasCompleteExistingIdentity() bool {
	return m.git.existingName != "" && isValidEmail(m.git.existingEmail)
}

// gitIdentityUnchanged reports whether the entered identity equals the
// existing global identity, in which case setup must not rewrite it.
func (m *SetupModel) gitIdentityUnchanged() bool {
	return m.hasCompleteExistingIdentity() &&
		strings.TrimSpace(m.git.gitFullName) == m.git.existingName &&
		strings.TrimSpace(m.git.gitEmail) == m.git.existingEmail
}
