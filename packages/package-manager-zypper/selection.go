package main

import (
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

// Selection kinds the plugin passes to zypper's --type option.
const (
	kindPackage = "package"
	kindPattern = "pattern"
)

// ZypperItem is the per-item payload accepted by the Zypper plugin.
type ZypperItem struct {
	sdk.PackagesItem
	RepoID string `json:"repo_id,omitempty" devex:"description=Expected repository alias for status checks"`
	Type   string `json:"type,omitempty"`
	Query  string `json:"query,omitempty"`
}

func (i ZypperItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i ZypperItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// ZypperSettings holds provider-wide settings for Zypper commands.
type ZypperSettings struct {
	Type  string `json:"type,omitempty"`
	Query string `json:"query,omitempty"`
}

// selection is a validated install, uninstall, or is-installed request: one
// resolvable kind and the identifiers of that kind.
type selection struct {
	kind  string
	names []string
}

// exactName matches a pattern name, which cannot carry a version relation.
var exactName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9+_.:-]*$`)

// packageSpec matches a name with an optional version relation, such as
// git>=2.40 or vim=9.1.
var packageSpec = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9+_.:-]*(?:(?:<|<=|=|>=|>)[A-Za-z0-9+_.:~-]+)?$`)

// bareName drops the version relation from a package request.
func bareName(spec string) string {
	if end := strings.IndexAny(spec, "<=>"); end >= 0 {
		return spec[:end]
	}
	return spec
}

// parseSelection resolves the type option (from settings, item.Type, or
// item.Options["type"], defaulting to package) and validates all identifiers.
// One kind applies to the whole request, as in zypper itself.
func parseSelection(items []ZypperItem, settings ZypperSettings) (selection, error) {
	sel := selection{}
	applyKind := func(value string) error {
		if value != kindPackage && value != kindPattern {
			return fmt.Errorf("unsupported zypper type %q: use package or pattern", value)
		}
		if sel.kind != "" && sel.kind != value {
			return fmt.Errorf("a request selects one type; got %s and %s", sel.kind, value)
		}
		sel.kind = value
		return nil
	}

	if settings.Type != "" {
		if err := applyKind(settings.Type); err != nil {
			return sel, err
		}
	}

	if len(items) == 0 {
		return sel, fmt.Errorf("no packages specified")
	}

	seen := make(map[string]bool)
	for _, item := range items {
		if item.Type != "" {
			if err := applyKind(item.Type); err != nil {
				return sel, err
			}
		}
		if rawType, ok := item.Options["type"]; ok {
			typeStr, isStr := rawType.(string)
			if !isStr || strings.TrimSpace(typeStr) == "" {
				return sel, fmt.Errorf("option --type requires a value")
			}
			if err := applyKind(typeStr); err != nil {
				return sel, err
			}
		}
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return sel, fmt.Errorf("invalid package name: %q", item.ID)
		}
		for _, name := range pkgs {
			if strings.HasPrefix(name, "-") {
				return sel, fmt.Errorf("invalid package name: %q", name)
			}
			if !seen[name] {
				seen[name] = true
				sel.names = append(sel.names, name)
			}
		}
	}

	if sel.kind == "" {
		sel.kind = kindPackage
	}
	if len(sel.names) == 0 {
		return sel, fmt.Errorf("no packages specified")
	}

	valid := packageSpec
	if sel.kind == kindPattern {
		valid = exactName
	}
	for _, name := range sel.names {
		if rpm.IsFile(name) {
			return sel, errRPMFile
		}
		if !valid.MatchString(name) {
			return sel, fmt.Errorf("invalid %s name: %q", sel.kind, name)
		}
	}
	return sel, nil
}
