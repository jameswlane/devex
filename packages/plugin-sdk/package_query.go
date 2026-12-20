package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	CommandDependents       = "dependents"
	CommandRepositoryStatus = "repository-status"
	CommandSecurityUpdates  = "security-updates"
	CommandPackageInfo      = "package-info"
	CommandAutoremove       = "autoremove"
)

// HandlePackageQuery registers a read-only, single-package query. Results
// are strings, never executable commands. The item ID is the package name.
func (p *Provider[Item, Settings]) HandlePackageQuery(command, description string, query func(context.Context, string) ([]string, error)) {
	p.info.Commands = append(p.info.Commands, PluginCommand{Name: command, Description: description, Privilege: &OperationPrivilege{Scope: ScopeUser}})
	p.Handle(command, func(ctx context.Context, cc *CommandContext, _ []Item, _ Settings) ([]Result, error) {
		if len(cc.Request.Items) != 1 {
			return nil, fmt.Errorf("%s requires one package", command)
		}
		name := requestItemID(cc.Request.Items[0])
		if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\x00\r\n") {
			return nil, fmt.Errorf("invalid package name %q", name)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lines, err := query(ctx, name)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if lines == nil {
			lines = []string{}
		}
		data, err := json.Marshal(lines)
		if err != nil {
			return nil, err
		}
		return []Result{{Item: name, Status: StatusPlanned, Data: data}}, nil
	})
}
