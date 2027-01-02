package main

import (
	"errors"
	"fmt"
	"os"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// winget exits with an HRESULT. These values come from winget-cli's
// src/AppInstallerSharedLib/Public/AppInstallerErrors.h.
const (
	hrNoApplicableInstaller        uint32 = 0x8A150010
	hrNoApplicationsFound          uint32 = 0x8A150014
	hrCommandRequiresAdmin         uint32 = 0x8A150019
	hrUpdateNotApplicable          uint32 = 0x8A15002B
	hrInstallerProhibitsElevation  uint32 = 0x8A150056
	hrSourceCertificateMismatch    uint32 = 0x8A15005E
	hrPackageAlreadyInstalled      uint32 = 0x8A150061
	hrAdminContextActionProhibited uint32 = 0x8A15007D
	hrPackageInUse                 uint32 = 0x8A150101
	hrInstallInProgress            uint32 = 0x8A150102
	hrFileInUse                    uint32 = 0x8A150103
	hrRestartToFinish              uint32 = 0x8A150109
	hrRestartFirst                 uint32 = 0x8A15010A
	hrRestartInitiated             uint32 = 0x8A15010B
	hrBlockedByPolicy              uint32 = 0x8A15010F
	hrInstallCancelledByUser       uint32 = 0x8A15010C
	hrInstallAlreadyInstalled      uint32 = 0x8A15010D
	// HRESULT_FROM_WIN32(ERROR_CANCELLED): the UAC prompt winget raised for
	// an installer that needs elevation was declined.
	hrElevationCancelled uint32 = 0x800704C7
)

// fakeExitCodes lets specs stand in for HRESULTs: recorder fakes are shell
// scripts and can only exit 0-255. It is nil outside tests.
var fakeExitCodes map[int]uint32

// hresult returns winget's exit status as the unsigned HRESULT it reports.
func hresult(err error) (uint32, bool) {
	var exit sdk.NativeExitStatus
	if err == nil || !errors.As(err, &exit) {
		return 0, false
	}
	var auth *sdk.AuthorizationError
	if errors.As(err, &auth) {
		return 0, false
	}
	code := exit.ExitCode()
	if mapped, ok := fakeExitCodes[code]; ok {
		return mapped, true
	}
	// Windows reports the status as an unsigned 32-bit value; keep the bits.
	return uint32(int32(code)), true //nolint:gosec // HRESULTs are 32-bit by definition
}

func restartNotice(id string) {
	fmt.Fprintf(os.Stderr, "Notice: Restart Windows to finish changes to %s.\n", id)
}

func wingetRestart(err error) bool {
	code, ok := hresult(err)
	return ok && (code == hrRestartToFinish || code == hrRestartInitiated)
}

func studioRestart(result *sdk.Result) {
	restartNotice(result.Item)
	result.Data = []byte(`{"restart_required":true}`)
}

func studioRefusals(items []WingetItem, err error) []sdk.Result {
	var auth *sdk.AuthorizationError
	if !errors.As(err, &auth) {
		return nil
	}
	var results []sdk.Result
	for _, item := range items {
		if item.VisualStudio != nil {
			results = append(results, studioFailure(item, err))
		}
	}
	return results
}

func studioFailure(item WingetItem, err error) sdk.Result {
	result := sdk.Result{Item: item.itemID(), Status: sdk.StatusFailed, Error: err.Error()}
	code, _ := hresult(err)
	var auth *sdk.AuthorizationError
	switch {
	case errors.As(err, &auth), code == hrCommandRequiresAdmin, code == 740, code == hrElevationCancelled:
		result.Data = []byte(`{"reason":"administrator_rights"}`)
	case code == hrInstallCancelledByUser, code == 1602, code == 5004, code == 0xC000013A:
		result.Data = []byte(`{"reason":"cancelled"}`)
	}
	return result
}

func explainStudioWinget(id string, err error) error {
	code, _ := hresult(err)
	switch code {
	case 0x8A150107:
		return fmt.Errorf("winget could not download %s. Check the network connection: %w", id, err)
	case hrBlockedByPolicy:
		return fmt.Errorf("winget could not install %s. Check policy and Visual Studio Installer logs in %%TEMP%%\\dd_*.log for failed installer checks: %w", id, err)
	}
	return explain(sdk.CommandInstall, id, "machine", err)
}

// https://learn.microsoft.com/visualstudio/install/use-command-line-parameters-to-install-visual-studio#error-codes
var setupReasons = map[uint32]string{
	1602:       "installation cancelled",
	5004:       "installation cancelled",
	0xC000013A: "installation cancelled because the installer closed",
	1001:       "another installation is running",
	1618:       "another installation is running",
	1003:       "Visual Studio is in use. Close it and retry",
	8006:       "Visual Studio is in use. Close it and retry",
	5003:       "download failed. Check the network connection",
	0xC0005291: "download failed. Check the network connection",
	5005:       "invalid installer arguments",
	5007:       "this computer does not meet the requirements",
	8001:       "Arm machine check failed",
	8002:       "background download precheck failed",
	8003:       "a selected component is out of support",
	8004:       "target directory check failed",
	8005:       "source payload verification failed",
	8010:       "unsupported operating system. Check the Visual Studio system requirements",
}

func setupResult(err error) (bool, error) {
	code, ok := hresult(err)
	if !ok {
		return false, err
	}
	switch code {
	case 3010, 1641:
		return true, nil
	case 740:
		return false, sdk.NewAuthorizationRequiredError(visualStudioAdmin, err)
	case hrElevationCancelled:
		return false, sdk.NewAuthorizationDeniedError("Windows elevation was declined for Visual Studio", sdk.ExitStatus(err), err)
	}

	reason := setupReasons[code]
	if reason == "" {
		reason = `check the logs in %TEMP%\dd_*.log`
	}
	return false, fmt.Errorf("setup.exe for Visual Studio failed with code %d: %s: %w", code, reason, err)
}

// isAlreadyDone reports a winget result that means the change is already in
// place: an installed package for install, a current one for upgrade.
func isAlreadyDone(command string, code uint32) bool {
	switch command {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		return code == hrPackageAlreadyInstalled || code == hrInstallAlreadyInstalled
	case sdk.CommandUpgrade:
		return code == hrUpdateNotApplicable
	}
	return false
}

func alreadyDoneMessage(command string) string {
	if command == sdk.CommandUpgrade {
		return "already up to date"
	}
	return "already installed; use upgrade to update it"
}

// explain adds actionable guidance to a failed change while keeping winget's
// exit status (and the SDK's authorization errors) for the caller.
func explain(command, id, scope string, err error) error {
	code, ok := hresult(err)
	if !ok {
		return fmt.Errorf("winget %s %s failed: %w", nativeVerb[command], id, err)
	}
	switch code {
	case hrSourceCertificateMismatch:
		return fmt.Errorf("winget could not verify the source certificate for %s (0x8A15005E). Please update App Installer from the Microsoft Store and retry: %w", id, err)
	case hrRestartFirst:
		return fmt.Errorf("winget %s %s made no changes. Restart Windows first and retry: %w", nativeVerb[command], id, err)
	case hrPackageInUse, hrFileInUse:
		return fmt.Errorf("%s or one of its files is in use. Close the application and retry: %w", id, err)
	case hrInstallInProgress:
		return fmt.Errorf("another installation is running. Wait for it to finish and retry %s: %w", id, err)
	case hrBlockedByPolicy:
		return fmt.Errorf("winget %s %s is blocked by policy: %w", nativeVerb[command], id, err)
	case hrElevationCancelled:
		return sdk.NewAuthorizationDeniedError(fmt.Sprintf(
			"Windows elevation was declined for %s; approve the UAC prompt, or run devex from a terminal opened with Run as administrator and use --scope=machine", id),
			sdk.ExitStatus(err), err)
	case hrInstallCancelledByUser:
		return fmt.Errorf("the %s installer for %s was cancelled, possibly by a declined UAC prompt; approve the prompt or run from an elevated terminal with --scope=machine: %w", nativeVerb[command], id, err)
	case hrCommandRequiresAdmin:
		return fmt.Errorf("winget %s %s requires administrator rights; run devex from a terminal opened with Run as administrator and use --scope=machine: %w", nativeVerb[command], id, err)
	case hrInstallerProhibitsElevation, hrAdminContextActionProhibited:
		return fmt.Errorf("winget %s %s cannot run from an elevated terminal; run devex from a regular terminal without --scope=machine: %w", nativeVerb[command], id, err)
	case hrNoApplicableInstaller:
		if scope != "" {
			return fmt.Errorf("%s has no installer for %s scope on this system; use the other scope or omit --scope: %w", id, scope, err)
		}
		return fmt.Errorf("%s has no installer for this system's architecture, scope or Windows version: %w", id, err)
	case hrNoApplicationsFound:
		if command == sdk.CommandInstall || command == sdk.CommandEnsureInstalled {
			return fmt.Errorf("no winget package has the identifier %s; check it with winget search: %w", id, err)
		}
		return fmt.Errorf("%s is not installed (winget found no installed package with this identifier): %w", id, err)
	}
	return fmt.Errorf("winget %s %s failed with 0x%08X: %w", nativeVerb[command], id, code, err)
}
