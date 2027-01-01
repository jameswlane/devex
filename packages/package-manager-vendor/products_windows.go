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

// packageCopy is one installation of a Windows Installer package.
type packageCopy struct {
	name, version string
	scope         sdk.OperationScope
}

// packageCopies asks Windows Installer who has a package and what it is called.
// The Installed apps list shows a package for one account among those for all
// users, one package can be there for both, and a program without administrator
// rights can write any name into this account's list. It returns none for a
// package of another account, and ok is false when Windows Installer can't tell.
func packageCopies(code string) (copies []packageCopy, ok bool) {
	for _, context := range []struct {
		id    uintptr
		scope sdk.OperationScope
	}{{contextUserManaged, sdk.ScopeUser}, {contextUserUnmanaged, sdk.ScopeUser}, {contextMachine, sdk.ScopeSystem}} {
		state, result := packageProperty(code, context.id, "State")
		if errors.Is(result, windows.ERROR_UNKNOWN_PRODUCT) {
			continue
		}
		if result != nil {
			return nil, false
		}
		// 1 is a package that is only offered, and 5 one that is installed.
		if state != "5" || slices.ContainsFunc(copies, func(c packageCopy) bool { return c.scope == context.scope }) {
			continue
		}
		name, nameErr := packageProperty(code, context.id, "InstalledProductName")
		version, versionErr := packageProperty(code, context.id, "VersionString")
		if nameErr != nil || versionErr != nil {
			return nil, false
		}
		copies = append(copies, packageCopy{name, version, context.scope})
	}
	return copies, true
}

func packageProperty(code string, context uintptr, property string) (string, error) {
	product, err := windows.UTF16PtrFromString(code)
	if err != nil {
		return "", err
	}
	name, err := windows.UTF16PtrFromString(property)
	if err != nil {
		return "", err
	}
	value := make([]uint16, 256)
	for {
		size := uint32(len(value)) //nolint:gosec // At most the size Windows asked for.
		// No account means this one, which is also required for the whole PC.
		result, _, _ := productInfo.Call(uintptr(unsafe.Pointer(product)), 0, context, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&value[0])), uintptr(unsafe.Pointer(&size)))
		switch errno := windows.Errno(result); {
		case errno == 0:
			return windows.UTF16ToString(value), nil
		case errors.Is(errno, windows.ERROR_MORE_DATA) && int(size) >= len(value):
			value = make([]uint16, size+1)
		default:
			return "", errno
		}
	}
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
			listed := product{
				key: name, name: text("DisplayName"), version: text("DisplayVersion"),
				uninstall: text("UninstallString"), quietUninstall: text("QuietUninstallString"),
				msi: msi == 1, scope: source.scope,
			}
			copies, known := []packageCopy(nil), false
			if listed.msi {
				copies, known = packageCopies(name)
			}
			if !known {
				products = append(products, listed)
			}
			for _, found := range copies {
				entry := listed
				entry.name, entry.version, entry.scope = found.name, found.version, found.scope
				if !packages[name+string(found.scope)] { // It can have a row for each of its scopes.
					packages[name+string(found.scope)] = true
					products = append(products, entry)
				}
			}
			_ = key.Close()
		}
	}
	return products, nil
}
