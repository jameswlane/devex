package main

import (
	"context"
	"fmt"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// noArguments wraps the handler of a command that always covers the whole
// desktop. Something named on the command line is refused before anything
// changes; the handler would ignore it and leave it without a result.
func noArguments[Item, Settings any](handler sdk.CommandHandler[Item, Settings]) sdk.CommandHandler[Item, Settings] {
	return func(ctx context.Context, cc *sdk.CommandContext, items []Item, settings Settings) ([]sdk.Result, error) {
		if len(items) > 0 {
			return nil, fmt.Errorf("%s takes no arguments", cc.Request.Command)
		}
		return handler(ctx, cc, items, settings)
	}
}

// oneValue refuses a second value for a command that uses one, given either
// as an argument or in setting.
func oneValue(cc *sdk.CommandContext, kind, flag, setting string) error {
	if n := len(cc.Request.Items); n > 1 || (n == 1 && setting != "") {
		return fmt.Errorf("%s takes one %s, as an argument or with --%s", cc.Request.Command, kind, flag)
	}
	return nil
}

// oneDirectory refuses a second directory for a command that uses one, given
// either as an argument or in setting.
func oneDirectory(cc *sdk.CommandContext, setting string) error {
	return oneValue(cc, "directory", "backup-dir", setting)
}
