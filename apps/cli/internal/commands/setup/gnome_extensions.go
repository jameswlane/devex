package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// gnomeExtensionID is what desktop-gnome accepts as an extension's UUID. One
// other ID makes it refuse the whole declaration.
var gnomeExtensionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@+-]*$`)

// The plan goes to a file to be read before its hash accepts it.
const gnomeExtensionSteps = `  devex plugin run desktop-gnome describe install-extensions --extensions=extensions.json > plan.json
  cat plan.json
If the plan is what you want, install them:
  devex plugin run desktop-gnome install-extensions --extensions=extensions.json --expected-plan="$(tr -d '\n' < plan.json | sha256sum | cut -d' ' -f1)"
`

// declaredExtension is an entry of the declaration install-extensions reads.
type declaredExtension struct {
	UUID string `json:"uuid"`
	Name string `json:"name,omitempty"`
}

// label is how setup names the extension, the same as desktop-gnome does.
func (e declaredExtension) label() string {
	id := e.UUID
	if !gnomeExtensionID.MatchString(id) {
		id = strconv.QuoteToGraphic(id)
	}
	if e.Name == "" {
		return id
	}
	return e.Name + " (" + id + ")"
}

// missingGnomeExtensions returns the configured extensions that a GNOME
// desktop doesn't have yet.
func missingGnomeExtensions(configured []types.GnomeExtension, detected platform.DetectionResult) []declaredExtension {
	if detected.OS != "linux" || !strings.EqualFold(detected.DesktopEnv, "gnome") {
		return nil
	}
	var missing []declaredExtension
	seen := map[string]bool{"": true}
	for _, extension := range configured {
		if seen[extension.ID] {
			continue
		}
		seen[extension.ID] = true
		if gnomeExtensionID.MatchString(extension.ID) && gnomeExtensionInstalled(extension.ID) {
			continue
		}
		declared := declaredExtension{UUID: extension.ID}
		// desktop-gnome refuses a name with characters that can hide text.
		if strings.TrimSpace(extension.Name) == extension.Name && !strings.ContainsFunc(extension.Name, func(r rune) bool { return !unicode.IsGraphic(r) }) {
			declared.Name = extension.Name
		}
		missing = append(missing, declared)
	}
	return missing
}

// gnomeExtensionInstalled looks in the directories GNOME Shell loads
// extensions from. Under sudo, they are the ones of the user behind it.
func gnomeExtensionInstalled(id string) bool {
	home, _ := os.UserHomeDir()
	if user, err := homeowner.InvokingUser(); err == nil && user != nil {
		home = user.HomeDir
	}
	dataHome := sdk.EnvForHome(home)("XDG_DATA_HOME")
	if dataHome == "" && home != "" {
		dataHome = filepath.Join(home, ".local", "share")
	}
	shared := os.Getenv("XDG_DATA_DIRS")
	if shared == "" {
		shared = "/usr/local/share:/usr/share"
	}
	for _, dir := range append([]string{dataHome}, filepath.SplitList(shared)...) {
		if dir == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "gnome-shell", "extensions", id, "metadata.json")); err == nil { // #nosec G703 -- the XDG directories are the user's own, and the ID has no separator
			return true
		}
	}
	return false
}

// renderGnomeExtensionsLeft names the configured extensions that are left to
// do, because setup doesn't install them, with the commands that do.
func renderGnomeExtensionsLeft(configured []types.GnomeExtension, detected platform.DetectionResult) string {
	missing := missingGnomeExtensions(configured, detected)
	if len(missing) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("GNOME extensions left to install (setup doesn't install the ones in your configuration):\n")
	var valid []declaredExtension
	for _, extension := range missing {
		b.WriteString("• " + extension.label())
		if gnomeExtensionID.MatchString(extension.UUID) {
			valid = append(valid, extension)
		} else {
			b.WriteString(" — not a valid extension ID, so correct it in the configuration")
		}
		b.WriteString("\n")
	}
	if len(valid) > 0 {
		// A list of two strings always encodes.
		list, _ := json.Marshal(valid)
		b.WriteString("In your GNOME session, declare them in a new folder and review the plan:\n")
		b.WriteString("  cd \"$(mktemp -d)\"\n")
		fmt.Fprintf(&b, `  printf '{"shell_version":"%%s","extensions":%%s}\n' "$(gnome-shell --version | cut -d' ' -f3)" '%s' > extensions.json`+"\n",
			strings.ReplaceAll(string(list), "'", `'\''`))
		b.WriteString(gnomeExtensionSteps)
	}
	b.WriteString("\n")
	return b.String()
}

func (m *SetupModel) renderGnomeExtensionsLeft() string {
	return renderGnomeExtensionsLeft(m.settings.DesktopEnvironments.GNOME.Extensions, m.system.detectedPlatform)
}

// renderGnomeExtensionsPreview says in the plan that setup leaves the
// configured extensions out.
func (m *SetupModel) renderGnomeExtensionsPreview() string {
	missing := missingGnomeExtensions(m.settings.DesktopEnvironments.GNOME.Extensions, m.system.detectedPlatform)
	if len(missing) == 0 {
		return ""
	}
	labels := make([]string, 0, len(missing))
	for _, extension := range missing {
		labels = append(labels, extension.label())
	}
	return fmt.Sprintf("  • GNOME extensions: not installed by setup, which ends with the commands for %s\n", strings.Join(labels, ", "))
}
