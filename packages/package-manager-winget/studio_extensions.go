package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// StudioExtension pairs a Marketplace item with the ID vswhere reports.
type StudioExtension struct {
	Name   string `json:"name" devex:"required,description=Marketplace itemName in publisher.extension form"`
	VSIXID string `json:"vsix_id" devex:"required,description=Identity ID from the extension VSIX manifest"`
}

var (
	marketplaceName = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)
	vsixIdentity    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)
)

func (vs VisualStudio) validateExtensions(product string) error {
	if vs.Extensions == nil {
		return nil
	}
	if len(vs.Extensions) == 0 {
		return errors.New("omit empty visual_studio.extensions")
	}
	if strings.HasSuffix(product, ".BuildTools") {
		return errors.New("visual_studio.extensions is not supported by BuildTools")
	}
	names, ids := map[string]bool{}, map[string]bool{}
	for _, ext := range vs.Extensions {
		if !marketplaceName.MatchString(ext.Name) {
			return fmt.Errorf("invalid Visual Studio extension name %q: use publisher.extension with letters, digits, hyphens or underscores", ext.Name)
		}
		if !vsixIdentity.MatchString(ext.VSIXID) {
			return fmt.Errorf("invalid vsix_id %q: use up to 255 letters, digits, dots, hyphens or underscores", ext.VSIXID)
		}
		name, id := strings.ToLower(ext.Name), strings.ToLower(ext.VSIXID)
		if names[name] || ids[id] {
			return fmt.Errorf("duplicate Visual Studio extension name or vsix_id: %s (%s)", ext.Name, ext.VSIXID)
		}
		names[name], ids[id] = true, true
	}
	return nil
}

func (in instance) missingExtensions(extensions []StudioExtension) []StudioExtension {
	if len(extensions) == 0 {
		return nil
	}
	present := map[string]bool{}
	for _, pkg := range in.Packages {
		if pkg.Extension {
			present[strings.ToLower(pkg.ID)] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(extensions), func(ext StudioExtension) bool {
		return present["component."+strings.ToLower(ext.VSIXID)]
	})
}

func (in instance) modifyArgs(config string) []string {
	args := []string{"modify", "--installPath", in.Path}
	if in.Channel != "" {
		args = append(args, "--channelId", in.Channel)
	}
	if config != "" {
		args = append(args, "--config", config)
	}
	return append(args, "--quiet", "--norestart")
}

func (s studioState) extensionCommand(path string) studioCommand {
	if s.current == nil {
		fresh := instance{Path: "<new installation>", Channel: "<new channel>"}
		return studioCommand{"setup.exe", fresh.modifyArgs(path)}
	}
	return studioCommand{s.installer, s.current.modifyArgs(path)}
}

func extensionConfig(extensions []StudioExtension) (string, error) {
	dir, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, "devex-*.vsconfig")
	if err != nil {
		return "", err
	}
	urls := make([]string, 0, len(extensions))
	for _, ext := range extensions {
		urls = append(urls, "https://marketplace.visualstudio.com/items?itemName="+ext.Name)
	}
	err = json.NewEncoder(file).Encode(map[string]any{"version": "1.0", "components": []string{}, "extensions": urls})
	return file.Name(), errors.Join(err, file.Close())
}

func extensionFailure(missing []StudioExtension, restart bool) error {
	names := make([]string, 0, len(missing))
	for _, ext := range missing {
		names = append(names, ext.Name)
	}
	advice := ""
	if restart {
		advice = "Restart Windows, then run the install again. If that does not help: "
	}
	return fmt.Errorf("extensions not installed: %s. "+advice+"Check that each one exists, is signed, and supports this Visual Studio version. Logs: %%TEMP%%\\dd_*.log", strings.Join(names, ", "))
}

func (p *WingetPlugin) installExtensions(ctx context.Context, item WingetItem, state studioState, restart bool) (studioState, bool, error) {
	path, err := extensionConfig(state.extensions)
	if path != "" {
		defer os.Remove(path)
	}
	if err != nil {
		return state, restart, err
	}
	again, err := p.runStudio(ctx, state.extensionCommand(path), item.itemID())
	// setup.exe exits 1 for a refused extension, and sometimes 0. Only the
	// instance itself says which ones are there.
	if code, ok := hresult(err); err != nil && (!ok || code != 1) {
		return state, restart, err
	}
	after, err := item.inspectStudio(ctx)
	restart = restart || again || (after.current != nil && after.current.Restart)
	if err == nil {
		err = item.verifyBase(after)
	}
	if err == nil && len(after.extensions) > 0 {
		err = extensionFailure(after.extensions, restart)
	}
	return after, restart, err
}
