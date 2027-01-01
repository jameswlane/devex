package utils

import (
	"context"
	"fmt"
	"os/exec"

	"github.com/jameswlane/devex/apps/cli/internal/log"
)

type Dependency struct {
	Name    string
	Command string
}

// CheckDependencies looks for dependencies on PATH and returns an error that
// names the first missing one. The caller reports it, or says what a dry run
// would do about it.
func CheckDependencies(ctx context.Context, dependencies []Dependency) error {
	for _, dep := range dependencies {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := exec.LookPath(dep.Command); err != nil {
			log.Debug("Missing dependency", "error", err, "name", dep.Name, "command", dep.Command)
			return fmt.Errorf("missing dependency: %s (command: %s)", dep.Name, dep.Command)
		}
		log.Info("Dependency available", "name", dep.Name, "command", dep.Command)
	}
	return nil
}
