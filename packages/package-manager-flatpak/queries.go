package main

import (
	"context"
	"fmt"
	"strings"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	var outputStr string
	var err error
	target, installed, _ := newInstallationChooser(nil, FlatpakSettings{}).chooseForApp(ctx, nil, packageName)
	if installed {
		outputStr, err = target.output(ctx, "info", string(target), packageName)
	} else {
		// A runtime is not in the app list, so look in both installations.
		outputStr, err = outputAsInvokingUser(ctx, "info", packageName)
	}
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check Flatpak repository status for %s", packageName))
		return issues, nil
	}

	if strings.Contains(outputStr, "Origin:") {
		if !strings.Contains(outputStr, "flathub") {
			issues = append(issues, fmt.Sprintf("Flatpak package %s not from official Flathub repository", packageName))
		}
	}

	return issues, nil
}
