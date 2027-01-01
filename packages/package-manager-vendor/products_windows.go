package main

import (
	"errors"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// systemDirectory asks Windows, because an administrator's terminal can have
// inherited another SystemRoot from an ordinary program.
func systemDirectory() string {
	directory, err := windows.GetSystemDirectory()
	if err != nil {
		return `C:\Windows\System32`
	}
	return directory
}

const uninstallKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`

// installedProducts reads the same registry keys as the Installed apps list.
func installedProducts() ([]product, error) {
	var products []product
	for _, source := range []struct {
		root  registry.Key
		view  uint32
		scope sdk.OperationScope
	}{
		{registry.CURRENT_USER, 0, sdk.ScopeUser},
		{registry.LOCAL_MACHINE, registry.WOW64_64KEY, sdk.ScopeSystem},
		{registry.LOCAL_MACHINE, registry.WOW64_32KEY, sdk.ScopeSystem},
	} {
		list, err := registry.OpenKey(source.root, uninstallKey, registry.ENUMERATE_SUB_KEYS|source.view)
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		names, err := list.ReadSubKeyNames(-1)
		_ = list.Close()
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			key, err := registry.OpenKey(source.root, uninstallKey+`\`+name, registry.QUERY_VALUE|source.view)
			if err != nil {
				continue // removed meanwhile, or not ours to read
			}
			text := func(value string) string {
				found, _, _ := key.GetStringValue(value)
				return found
			}
			msi, _, _ := key.GetIntegerValue("WindowsInstaller")
			products = append(products, product{
				key: name, name: text("DisplayName"), version: text("DisplayVersion"),
				uninstall: text("UninstallString"), quietUninstall: text("QuietUninstallString"),
				msi: msi == 1, scope: source.scope,
			})
			_ = key.Close()
		}
	}
	return products, nil
}
