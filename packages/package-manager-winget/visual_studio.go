package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const visualStudioAdmin = "Visual Studio requires administrator rights. Set scope: system on the install option and run DevEx from a terminal opened with Run as administrator"

// VisualStudio lists the packages that must coexist in a single instance.
type VisualStudio struct {
	Extensions []StudioExtension `json:"extensions,omitempty" devex:"description=Signed Marketplace extensions to install for all users"`
	WindowsSDK string            `json:"windows_sdk,omitempty" devex:"description=Windows SDK version such as 10.0.26100 or 10.0.26100.0"`
	Workloads  []string          `json:"workloads,omitempty" devex:"description=Microsoft.VisualStudio.Workload.* IDs to install and verify"`
	Components []string          `json:"components,omitempty" devex:"description=Component IDs to install and verify including any required recommended components"`
}

// Reject misspelled keys and unchecked installer options even in direct requests.
func (vs *VisualStudio) UnmarshalJSON(data []byte) error {
	type fields VisualStudio
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var raw struct {
		*fields
		SDK json.RawMessage `json:"windows_sdk"`
	}
	raw.fields = (*fields)(vs)
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	if raw.SDK != nil && (json.Unmarshal(raw.SDK, &vs.WindowsSDK) != nil || !sdkVersion.MatchString(vs.WindowsSDK)) {
		return errors.New("visual_studio.windows_sdk must be 10.0.<5-digit build> with optional .0, for example 10.0.26100")
	}
	return nil
}

type product struct{ id, version, year, licence string }

var products = func() map[string]product {
	// The CLI hides full URLs in a plugin's notes, so name the page without https.
	const terms = " Terms: visualstudio.microsoft.com/license-terms/"
	const paid = "Licence: paid, per user. Without a subscription or product key it runs as a 30-day trial."
	table := make(map[string]product)
	add := func(edition, licence, terms22, terms26 string) {
		id := "Microsoft.VisualStudio.Product." + edition
		table["Microsoft.VisualStudio.2022."+edition] = product{id, "[17.0,18.0)", "2022", licence + terms + "vs2022-ga-" + terms22 + "/"}
		table["Microsoft.VisualStudio."+edition] = product{id, "[18.0,)", "2026", licence + terms + "vs2026-ga-" + terms26 + "/"}
	}
	add("BuildTools", "Licence: needs a licence for a Visual Studio edition, except to build open source C++ dependencies.", "diagnosticbuildtools", "diagnostic-buildtools")
	add("Community", "Licence: free for individuals, open source, education and research, and up to 5 users in an organization with no more than 250 PCs or users and US$1 million annual revenue.", "community", "community")
	for _, edition := range []string{"Professional", "Enterprise"} {
		add(edition, paid, "proenterprise", "pro-enterprise")
	}
	return table
}()

var studioChannel = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]*$")

var studioID = regexp.MustCompile(`^[A-Za-z0-9]+(\.[A-Za-z0-9]+)*$`)

var sdkVersion = regexp.MustCompile(`^10\.0\.([0-9]{5})(?:\.0)?$`)

func (vs VisualStudio) sdkID() string {
	match := sdkVersion.FindStringSubmatch(vs.WindowsSDK)
	if match == nil {
		return ""
	}
	if match[1] >= "22000" {
		return "Microsoft.VisualStudio.Component.Windows11SDK." + match[1]
	}
	return "Microsoft.VisualStudio.Component.Windows10SDK." + match[1]
}

func (vs VisualStudio) ids() []string {
	ids := slices.Concat(vs.Workloads, vs.Components)
	if id := vs.sdkID(); id != "" {
		ids = append(ids, id)
	}
	return ids
}

func (vs VisualStudio) validate(pkgs []string) error {
	if len(pkgs) != 1 || products[pkgs[0]].id == "" {
		return fmt.Errorf("visual_studio requires exactly one supported package: %s", strings.Join(slices.Sorted(maps.Keys(products)), ", "))
	}
	ids := vs.ids()
	if len(ids) == 0 || (vs.Workloads != nil && len(vs.Workloads) == 0) || (vs.Components != nil && len(vs.Components) == 0) {
		return errors.New("visual_studio requires at least one workload, component or Windows SDK; omit empty lists")
	}
	if err := vs.validateExtensions(pkgs[0]); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, id := range ids {
		if len(id) > 128 || !studioID.MatchString(id) {
			return fmt.Errorf("invalid Visual Studio ID %q: use up to 128 letters, digits and dots with no empty segments", id)
		}
		key := strings.ToLower(id)
		workload := strings.HasPrefix(key, "microsoft.visualstudio.workload.")
		if i < len(vs.Workloads) && !workload {
			return fmt.Errorf("visual_studio.workloads requires Microsoft.VisualStudio.Workload.* IDs, got %q", id)
		}
		if i >= len(vs.Workloads) && workload {
			return fmt.Errorf("put %q in visual_studio.workloads instead of components", id)
		}
		if seen[key] {
			return fmt.Errorf("duplicate Visual Studio ID %q", id)
		}
		seen[key] = true
	}
	return nil
}

type instance struct {
	ID         string `json:"instanceId"`
	Path       string `json:"installationPath"`
	Version    string `json:"installationVersion"`
	Channel    string `json:"channelId"`
	Complete   bool   `json:"isComplete"`
	Launchable bool   `json:"isLaunchable"`
	Restart    bool   `json:"isRebootRequired"`
	Packages   []struct {
		ID        string `json:"id"`
		Extension bool   `json:"extension"`
	} `json:"packages"`
}

type studioState struct {
	current    *instance
	instances  []instance
	missing    []string
	extensions []StudioExtension
	installer  string
}

func (s studioState) installed() bool {
	return len(s.extensions) == 0 && s.baseInstalled()
}

func (s studioState) baseInstalled() bool {
	return s.current != nil && len(s.missing) == 0 && (s.current.Complete || s.current.Restart)
}

func (in instance) missing(ids []string) []string {
	present := make(map[string]bool, len(in.Packages))
	for _, pkg := range in.Packages {
		present[strings.ToLower(pkg.ID)] = true
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return present[strings.ToLower(id)] })
}

// vswhere reports dotted numeric versions, including a fourth build segment.
func newer(a, b string) bool {
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	return slices.CompareFunc(left, right, func(x, y string) int {
		x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
		if len(x) != len(y) {
			return len(x) - len(y)
		}
		return strings.Compare(x, y)
	}) > 0
}

var locateInstaller = installerDirectory

func (i WingetItem) inspectStudio(ctx context.Context) (studioState, error) {
	ids := i.VisualStudio.ids()
	state := studioState{missing: ids, extensions: i.VisualStudio.Extensions}
	if err := ctx.Err(); err != nil {
		return state, err
	}
	dir, err := locateInstaller()
	if err != nil {
		return state, fmt.Errorf("locate Visual Studio Installer: %w", err)
	}
	if dir == "" {
		return state, nil
	}
	state.installer = filepath.Join(dir, "setup.exe")
	where := filepath.Join(dir, "vswhere.exe")
	if _, err := os.Stat(where); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, err := os.Stat(state.installer); err == nil {
				return state, fmt.Errorf("cannot tell whether %s is installed: vswhere.exe is missing from %s. Repair Visual Studio Installer, then retry", i.itemID(), dir)
			}
			return state, nil
		}
		return state, fmt.Errorf("locate vswhere.exe: %w", err)
	}
	prod := products[i.effectivePackages()[0]]
	args := []string{"-all", "-products", prod.id, "-version", prod.version, "-include", "packages", "-format", "json", "-utf8"}
	var out bytes.Buffer
	err = sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: queryPrivilege(request{})}, Name: where, Args: args}, sdk.OperationIO{Stdout: &out, Stderr: os.Stderr})
	if ctx.Err() != nil {
		return state, ctx.Err()
	}
	if err != nil {
		return state, fmt.Errorf("vswhere.exe failed: %w", err)
	}
	return state.selectInstance(out.Bytes())
}

func (s studioState) selectInstance(data []byte) (studioState, error) {
	ids, extensions := s.missing, s.extensions
	var instances []instance
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &instances); err != nil {
		return s, fmt.Errorf("invalid vswhere JSON: %w", err)
	}
	if instances == nil {
		return s, errors.New("invalid vswhere JSON: expected an array of instances")
	}
	s.instances = instances
	for index := range instances {
		in := &instances[index]
		if in.ID == "" || in.Version == "" {
			return s, errors.New("invalid vswhere JSON: missing instanceId or installationVersion")
		}
		if !filepath.IsAbs(in.Path) || strings.Contains(in.Path, `"`) || strings.IndexFunc(in.Path, unicode.IsControl) >= 0 {
			return s, fmt.Errorf("invalid vswhere installationPath for %s", in.ID)
		}
		if in.Channel != "" && !studioChannel.MatchString(in.Channel) {
			return s, fmt.Errorf("invalid vswhere channelId for %s", in.ID)
		}
		missing := in.missing(ids)
		wanted := in.missingExtensions(extensions)
		satisfied := len(missing) == 0 && len(wanted) == 0 && (in.Complete || in.Restart)
		if s.current == nil || (!s.installed() && (satisfied || newer(in.Version, s.current.Version))) {
			s.current, s.missing, s.extensions = in, missing, wanted
		}
	}
	return s, nil
}
