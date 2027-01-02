package sdk

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
// Return an error when a command of the query fails, with any lines found.
func (p *Provider[Item, Settings]) HandlePackageQuery(command, description string, query func(context.Context, string) ([]string, error)) {
	p.HandlePackageItemQuery(command, description, func(ctx context.Context, _ *CommandContext, name string, _ Item, _ Settings) ([]string, error) {
		return query(ctx, name)
	})
}

// HandlePackageItemQuery passes the command context, decoded item and settings to queries that need
// more than the package ID, such as the repository declared by an application.
func (p *Provider[Item, Settings]) HandlePackageItemQuery(command, description string, query func(context.Context, *CommandContext, string, Item, Settings) ([]string, error)) {
	if !p.info.HasCommand(command) {
		p.info.Commands = append(p.info.Commands, PluginCommand{Name: command, Description: description, Privilege: &OperationPrivilege{Scope: ScopeUser}})
	}
	p.Handle(command, func(ctx context.Context, cc *CommandContext, items []Item, settings Settings) ([]Result, error) {
		if len(cc.Request.Items) != 1 || len(items) != 1 {
			return nil, fmt.Errorf("%s requires one package", command)
		}
		name := requestItemID(cc.Request.Items[0])
		if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\x00\r\n") {
			return nil, fmt.Errorf("invalid package name %q", ShownOperand(name))
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lines, err := query(ctx, cc, name, items[0], settings)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return QueryResult(ShownOperand(name), lines, err)
	})
}

// QueryResult returns the result of a query for the package name. A query that
// fails part of the way keeps the lines it found, next to its error.
func QueryResult(name string, lines []string, queryErr error) ([]Result, error) {
	if queryErr != nil && len(lines) == 0 {
		return nil, queryErr
	}
	if lines == nil {
		lines = []string{}
	}
	data, err := json.Marshal(lines)
	if err != nil {
		return nil, errors.Join(queryErr, err)
	}
	if queryErr != nil {
		return []Result{{Item: name, Status: StatusFailed, Data: data, Error: queryErr.Error()}}, queryErr
	}
	return []Result{{Item: name, Status: StatusPlanned, Data: data}}, nil
}

// RunQuery runs a read-only native command with English messages. Its error
// names the command and gives the tool's own reason. Some tools use an exit
// status for an answer such as "no updates", so it returns the output and
// ExitStatus reads the status even then.
func RunQuery(ctx context.Context, name string, args ...string) (stdout, stderr string, err error) {
	return RunQueryWithEnv(ctx, nil, name, args...)
}

// RunQueryWithEnv adds tool-specific settings to a read-only query.
func RunQueryWithEnv(ctx context.Context, env []string, name string, args ...string) (stdout, stderr string, err error) {
	cmd := NewCommandContext(ctx, name, args...)
	cmd.Env = append(append(cmd.Environ(), env...), "LC_ALL=C")
	var out, diagnostics bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostics
	err = cmd.Run()
	stdout, stderr = out.String(), diagnostics.String()
	if ctx.Err() != nil {
		return stdout, stderr, ctx.Err()
	}
	if err != nil {
		err = QueryError(strings.Join(append([]string{name}, args...), " "), cmp.Or(strings.TrimSpace(stderr), stdout), err)
	}
	return stdout, stderr, err
}

// QueryError says on one line which command failed and why. It wraps err, so
// that ExitStatus still finds the exit status.
func QueryError(command, reason string, err error) error {
	if reason = strings.Join(strings.Fields(reason), " "); reason != "" {
		return fmt.Errorf("%s: %w: %s", command, err, reason)
	}
	return fmt.Errorf("%s: %w", command, err)
}

// InfoField returns the first matching label from colon-separated package details.
func InfoField(info, field string) string {
	for line := range strings.Lines(info) {
		if label, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(label) == field {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
