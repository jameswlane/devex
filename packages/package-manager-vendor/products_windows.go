package main

import (
	"errors"
	"slices"
	"unsafe"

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

var productInfo = windows.NewLazySystemDLL("msi.dll").NewProc("MsiGetProductInfoExW")

// The ways Windows Installer keeps a package: two for one account, and one for
// the whole PC.
const (
	contextUserManaged   = 1
	contextUserUnmanaged = 2
	contextMachine       = 4
)

// packageScopes asks Windows Installer who has a package, because the Installed
// apps list shows a package for one account among those for all users, and one
// package can be there for both. It returns none for a package of another
// account, and listed when it can't tell.
func packageScopes(code string, listed sdk.OperationScope) []sdk.OperationScope {
	product, err := windows.UTF16PtrFromString(code)
	if err != nil {
		return []sdk.OperationScope{listed}
	}
	property, err := windows.UTF16PtrFromString("State")
	if err != nil {
		return []sdk.OperationScope{listed}
	}
	var scopes []sdk.OperationScope
	for _, context := range []struct {
		id    uintptr
		scope sdk.OperationScope
	}{{contextUserManaged, sdk.ScopeUser}, {contextUserUnmanaged, sdk.ScopeUser}, {contextMachine, sdk.ScopeSystem}} {
		var value [16]uint16
		size := uint32(len(value))
		// No account means this one, which is also required for the whole PC.
		result, _, _ := productInfo.Call(uintptr(unsafe.Pointer(product)), 0, context.id, uintptr(unsafe.Pointer(property)), uintptr(unsafe.Pointer(&value[0])), uintptr(unsafe.Pointer(&size)))
		switch windows.Errno(result) {
		case 0:
			// 1 is a package that is only offered, and 5 one that is installed.
			if windows.UTF16ToString(value[:]) == "5" && !slices.Contains(scopes, context.scope) {
				scopes = append(scopes, context.scope)
			}
		case windows.ERROR_UNKNOWN_PRODUCT:
		default:
			return []sdk.OperationScope{listed}
		}
	}
	return scopes
}

const uninstallKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`

// installedProducts reads the same registry keys as the Installed apps list.
func installedProducts() ([]product, error) {
	var products []product
	packages := map[string]bool{}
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
			scopes := []sdk.OperationScope{source.scope}
			if msi == 1 {
				scopes = nil
				if !packages[name] {
					packages[name] = true // It can have a row for each of its scopes.
					scopes = packageScopes(name, source.scope)
				}
			}
			for _, scope := range scopes {
				products = append(products, product{
					key: name, name: text("DisplayName"), version: text("DisplayVersion"),
					uninstall: text("UninstallString"), quietUninstall: text("QuietUninstallString"),
					msi: msi == 1, scope: scope,
				})
			}
			_ = key.Close()
		}
	}
	return products, nil
}
