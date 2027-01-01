package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// screenSaverScript chooses a screen saver with System Events, Apple's scripting
// interface for it. macOS asks the user once to allow that. The arguments are the
// name, and "set" to choose it. The output is whether macOS knows the name, and
// the name of the one in use. The idle time has a property too, but macOS 26
// answers it with an error.
const screenSaverScript = `on run argv
	set wanted to item 1 of argv
	tell application "System Events"
		if (count of argv) > 1 then set current screen saver to screen saver wanted
		set known to exists screen saver wanted
		set inUse to ""
		try
			set inUse to (name of current screen saver) as text
		end try
		return (known as text) & linefeed & inUse
	end tell
end run`

// screenSaverMacOS is the first version where this is known to work. macOS 14 is
// reported to ignore the choice, and DevEx was not tried on 15.
const screenSaverMacOS = 26

var errNoScreenSaver = errors.New("macOS has no screen saver")

type screenSaverChange struct{ before, after string }

func (c screenSaverChange) changed() bool { return !strings.EqualFold(c.before, c.after) }

func (p *SystemSetupPlugin) planScreenSaver(ctx context.Context, name string) (screenSaverChange, error) {
	out, err := p.dockOutput(ctx, "/usr/bin/sw_vers", "-productVersion")
	if err != nil {
		return screenSaverChange{}, fmt.Errorf("read the macOS version: %w", err)
	}
	version := strings.TrimSpace(string(out))
	major, _, _ := strings.Cut(version, ".")
	if number, err := strconv.Atoi(major); err != nil || number < screenSaverMacOS {
		return screenSaverChange{}, fmt.Errorf("screensaver needs macOS %d or later, and this is macOS %s; choose the screen saver in System Settings", screenSaverMacOS, version)
	}
	known, current, err := p.runScreenSaver(ctx, name)
	if err != nil {
		return screenSaverChange{}, err
	}
	if !known {
		return screenSaverChange{}, fmt.Errorf("%w named %q", errNoScreenSaver, name)
	}
	return screenSaverChange{before: current, after: name}, nil
}

// setScreenSaver waits until macOS reports the new one, like setWallpaper.
func (p *SystemSetupPlugin) setScreenSaver(ctx context.Context, name string) error {
	_, current, err := p.runScreenSaver(ctx, name, "set")
	for attempt := 1; err == nil && !strings.EqualFold(current, name); attempt++ {
		if attempt == wallpaperAttempts {
			return fmt.Errorf("macOS did not keep the screen saver %q", name)
		}
		if err := p.settleWallpaper(ctx); err != nil {
			return err
		}
		_, current, err = p.runScreenSaver(ctx, name)
	}
	return err
}

func (p *SystemSetupPlugin) settleWallpaper(ctx context.Context) error {
	wait := p.dockSettle
	if wait == 0 {
		wait = time.Second
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}

func (p *SystemSetupPlugin) runScreenSaver(ctx context.Context, arguments ...string) (known bool, current string, err error) {
	out, err := p.dockOutput(ctx, "/usr/bin/osascript", append([]string{"-e", screenSaverScript}, arguments...)...)
	if err != nil {
		if strings.Contains(err.Error(), "-1743") {
			return false, "", fmt.Errorf("macOS doesn't let this app use System Events; allow it in System Settings > Privacy & Security > Automation: %w", err)
		}
		return false, "", fmt.Errorf("ask macOS for the screen saver: %w", err)
	}
	answer, current, found := strings.Cut(strings.TrimRight(string(out), "\n"), "\n")
	if !found && answer != "true" && answer != "false" {
		return false, "", fmt.Errorf("ask macOS for the screen saver: unexpected answer %q", out)
	}
	return answer == "true", strings.TrimSpace(current), nil
}
