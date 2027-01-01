package main

import (
	"errors"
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

var productInfo = windows.NewLazySystemDLL("msi.dll").NewProc("MsiGetProductInfoW")

// packageScope asks Windows Installer who has a package, because the Installed
// apps list shows a package for one account among those for all users. It
// returns "" for a package of another account, and listed when it can't tell.
func packageScope(code string, listed sdk.OperationScope) sdk.OperationScope {
	product, err := windows.UTF16PtrFromString(code)
	if err != nil {
		return listed
	}
	property, err := windows.UTF16PtrFromString("AssignmentType")
	if err != nil {
		return listed
	}
	var value [8]uint16
	size := uint32(len(value))
	result, _, _ := productInfo.Call(uintptr(unsafe.Pointer(product)), uintptr(unsafe.Pointer(property)), uintptr(unsafe.Pointer(&value[0])), uintptr(unsafe.Pointer(&size)))
	switch {
	case windows.Errno(result) == windows.ERROR_UNKNOWN_PRODUCT:
		return ""
	case result != 0:
		return listed
	case windows.UTF16ToString(value[:]) == "0":
		return sdk.ScopeUser
	}
	return sdk.ScopeSystem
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
			scope := source.scope
			if msi == 1 {
				if scope = packageScope(name, scope); scope == "" {
					_ = key.Close()
					continue
				}
			}
			products = append(products, product{
				key: name, name: text("DisplayName"), version: text("DisplayVersion"),
				uninstall: text("UninstallString"), quietUninstall: text("QuietUninstallString"),
				msi: msi == 1, scope: scope,
			})
			_ = key.Close()
		}
	}
	return products, nil
}
