package tryrun

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type Journal struct {
	Spec      Spec
	Write     func(Result) error
	Check     func(context.Context, types.CrossPlatformApp) bool
	mu        sync.Mutex
	err       error
	before    units
	scanErr   error
	Installed map[string]bool
}

func Append(result Result) error {
	f, err := os.OpenFile(Output, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := json.NewEncoder(f).Encode(result); err != nil {
		return err
	}
	return f.Sync()
}

func (j *Journal) record(s Step, status, detail string) {
	if j.err == nil {
		j.err = j.Write(Result{s.ID, status, clean(detail, nil)})
	}
}

func (j *Journal) Begin(ctx context.Context, apps []types.CrossPlatformApp, omitted map[string]string) error {
	j.Installed = map[string]bool{}
	j.before, j.scanErr = snapshot(unitDirs)
	for _, s := range j.Spec.Steps {
		if s.Skip != "" || s.Kind == Services && s.Index == 1 {
			continue
		}
		if why := omitted[s.Group]; why != "" && appStep(s.Kind) {
			j.record(s, NotTried, why)
			continue
		}
		if s.Kind == Script {
			for _, a := range apps {
				if a.Name == s.Group {
					if why := inspectScript(ctx, scriptURL(a.SelectedOption())); why != "" {
						j.record(s, NotTried, why)
					} else {
						j.record(s, checked, "script searched")
					}
				}
			}
		}
	}
	return j.err
}
func appStep(kind string) bool {
	return kind == Install || kind == File || kind == Pre || kind == Post || kind == Services || kind == Script
}

func (j *Journal) Finish(ctx context.Context, apps []types.CrossPlatformApp) error {
	after, err := snapshot(unitDirs)
	grouped, checkErr := newUnits(j.before, after, apps, func(path string) string { return packageOf(ctx, path) })
	for _, s := range j.Spec.Steps {
		if s.Kind != Services || s.Skip != "" {
			continue
		}
		if s.Index == 0 && !slices.ContainsFunc(apps, func(a types.CrossPlatformApp) bool { return a.Name == s.Group }) {
			continue
		}
		key := s.Group
		if s.Index == 1 {
			key = ""
		}
		switch {
		case j.scanErr != nil || err != nil || checkErr != nil:
			j.record(s, NotTried, "service files couldn't be checked")
		case len(grouped[key]) > 0:
			j.record(s, NotTried, unitSummary(grouped[key]))
		default:
			j.record(s, checked, "service files checked")
		}
	}
	return j.err
}

func (j *Journal) Observe(ctx context.Context, a types.CrossPlatformApp, status string, cause error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	opt := a.SelectedOption()
	confirmed := false
	switch status {
	case "skipped":
		confirmed = prepared(j.Spec.Image, opt)
	case "installed":
		confirmed = opt.Provider != types.InstallMethodConfig && j.Check(ctx, a)
	}
	checkedConfig := false
	for _, s := range j.Spec.Steps {
		if s.Group != a.Name || s.Skip != "" || s.Kind != File && s.Kind != Pre && s.Kind != Post {
			continue
		}
		if cause != nil || status != "installed" {
			j.record(s, NotTried, "step didn't run or finish")
			continue
		}
		outcome, detail := checkAction(ctx, s, opt)
		j.record(s, outcome, detail)
		checkedConfig = checkedConfig || outcome == Worked
	}
	for _, s := range j.Spec.Steps {
		if s.Group != a.Name || s.Skip != "" || s.Kind != Install {
			continue
		}
		switch {
		case cause != nil:
			j.record(s, Failed, opt.Provider+": "+cause.Error())
		case status == "skipped" && !confirmed:
			j.record(s, NotTried, "already installed before this step")
		case status == "restart_needed":
			j.record(s, NotTried, "needs a restart")
		case confirmed:
			j.record(s, Worked, "installed with "+opt.Provider)
			j.Installed[a.Name] = true
		case checkedConfig && opt.Provider == types.InstallMethodConfig:
			j.record(s, Worked, "configuration applied")
		default:
			j.record(s, NotTried, unchecked)
		}
	}
}

// prepared is true for an app that the image preparation already installed the
// same way. Its own package source or flags were not used then.
func prepared(image trybox.Image, opt types.InstallOption) bool {
	manager := map[string]string{"ubuntu": "apt", "debian": "apt", "fedora": "dnf", "centos": "dnf", "arch": "pacman", "archlinux": "pacman", "opensuse-leap": "zypper", "opensuse-tumbleweed": "zypper", "opensuse": "zypper"}[image.Distribution]
	if manager == "" || manager != opt.Provider || len(opt.Packages()) == 0 || opt.HasProviderSources() || len(opt.Flags()) > 0 {
		return false
	}
	for _, pkg := range opt.Packages() {
		if !slices.Contains(image.Packages, pkg) {
			return false
		}
	}
	return true
}

func checkAction(ctx context.Context, s Step, opt types.InstallOption) (string, string) {
	if s.Kind == File {
		path, err := configfiles.Expand(opt.ConfigFiles[s.Index].Destination)
		if err != nil {
			return NotTried, unchecked
		}
		return checkFile(opt.ConfigFiles[s.Index].Source, path)
	}
	hooks := opt.Hooks.PostInstall
	if s.Kind == Pre {
		hooks = opt.Hooks.PreInstall
	}
	h := hooks[s.Index]
	status, detail := NotTried, unchecked
	if h.Copy != nil {
		path := utils.ExpandUserPlaceholders(h.Copy.Destination, sdk.UserIdentity{HomeDir: trybox.Home, Username: trybox.User})
		if status, detail = checkFile(h.Copy.Source, path); status != Worked {
			return status, detail
		}
	}
	if h.HasShellActions() {
		preview, err := shellrc.PreviewHook(ctx, h)
		if err != nil || len(preview.Actions) == 0 {
			return NotTried, unchecked
		}
		for _, action := range preview.Actions {
			if !action.Present {
				return NotTried, unchecked
			}
		}
		status, detail = Worked, "startup lines present"
	}
	if strings.TrimSpace(h.Shell) != "" || h.Sleep > 0 {
		return ran, unchecked
	}
	return status, detail
}

// checkFile compares the contents, because a refused copy leaves an older file
// or a link in place and only prints a warning.
func checkFile(source, path string) (string, string) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return NotTried, unchecked
	}
	want, err := os.ReadFile(source)
	if err != nil {
		return NotTried, unchecked
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		return NotTried, path + " doesn't have the contents of the configured file"
	}
	return Worked, path + " is present"
}
