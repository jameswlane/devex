// configcheck is the read-only CI entry point for the shipped configuration tree.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configcatalog"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

func main() {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	// Providers come from plugin manifests. The shipped catalog is checked
	// against the repository's own plugins, not a registry.
	packages := filepath.Join(root, "..", "..", "packages")
	if len(os.Args) > 2 {
		packages = os.Args[2]
	}
	manifests, err := providers.ReadMetadataDir(packages)
	if err != nil || len(manifests) == 0 {
		fmt.Fprintf(os.Stderr, "reading plugin manifests from %s: %v\n", packages, err)
		os.Exit(1)
	}
	providers.SetIndex(manifests)
	var diagnostics []config.Diagnostic
	diagnostics, err = configcatalog.Validate(context.Background(), root)
	failed := err != nil
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity != config.SeverityError {
			continue
		}
		failed = true
		fmt.Fprintf(os.Stderr, "%s: %s: %s\n", diagnostic.File, diagnostic.Field, diagnostic.Message)
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("Shipped configuration and asset validation passed")
}
