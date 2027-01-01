// Package agentskills ships the DevEx Agent Skill (https://agentskills.io) so
// coding agents get version-matched, tested instructions for using the CLI.
// The canonical source is the devex directory; CLI and help changes must update
// it in the same pull request.
package agentskills

import (
	"embed"
	"fmt"
	"io/fs"
)

//go:embed devex
var files embed.FS

// SkillName is the skill's name and directory.
const SkillName = "devex"

// Bundle returns the complete embedded skill directory, rooted at the skill name.
func Bundle() (fs.FS, error) {
	bundle, err := fs.Sub(files, SkillName)
	if err != nil {
		return nil, fmt.Errorf("open embedded skill bundle: %w", err)
	}
	return bundle, nil
}
