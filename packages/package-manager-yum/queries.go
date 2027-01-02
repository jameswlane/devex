package main

import (
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

func (p *YumPlugin) repositoryStatus(ctx context.Context, _ *sdk.CommandContext, name string, item YumItem, _ YumSettings) ([]string, error) {
	command, err := p.backend()
	if err != nil {
		return nil, err
	}
	pkg, err := queryName(name)
	if err != nil {
		return nil, err
	}
	return rpm.RepositoryStatus(ctx, pkg, command, []string{"--cacheonly"}, item.RepoID)
}
