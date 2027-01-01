package main

import (
	"context"

	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

func (p *YumPlugin) repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	command, err := p.backend()
	if err != nil {
		return nil, err
	}
	return rpm.RepositoryStatus(ctx, packageName, command)
}
