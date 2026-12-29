package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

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

// describeNoArguments wraps a describe handler so whole-desktop commands
// refuse arguments in previews just as they do when run.
func describeNoArguments[Item, Settings any](handler sdk.DescribeHandler[Item, Settings], commands ...string) sdk.DescribeHandler[Item, Settings] {
	return func(ctx context.Context, cc *sdk.CommandContext, targetCommand string, items []Item, settings Settings) (sdk.Description, error) {
		if len(items) > 0 && slices.Contains(commands, targetCommand) {
			return sdk.Description{}, fmt.Errorf("%s takes no arguments", targetCommand)
		}
		return handler(ctx, cc, targetCommand, items, settings)
	}
}

// oneValue refuses a second value for a command that uses one, given either
// as an argument or in setting. n is the number of decoded items, which also
// counts the words after "--".
func oneValue(cc *sdk.CommandContext, n int, kind, flag, setting string) error {
	if n > 1 {
		return fmt.Errorf("%s takes one %s, as an argument or with --%s", cc.Request.Command, kind, flag)
	}
	if n == 1 && setting != "" {
		return fmt.Errorf("%s got %s as an argument and another from --%s or your config; give only one", cc.Request.Command, indefinite(kind), flag)
	}
	return nil
}

func indefinite(noun string) string {
	if noun != "" && strings.ContainsRune("aeiouAEIOU", rune(noun[0])) {
		return "an " + noun
	}
	return "a " + noun
}

// oneDirectory refuses a second directory for a command that uses one, given
// either as an argument or in setting.
func oneDirectory(cc *sdk.CommandContext, n int, setting string) error {
	return oneValue(cc, n, "directory", "backup-dir", setting)
}
