package commands_test

import (
	"fmt"
	"sort"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// miseSpecs renders a catalog mise item's structured tools as mise CLI specs
// ([backend:]tool[[k=v,...]][@version]), so catalog specs can compare against
// the commands mise actually runs.
func miseSpecs(opt types.InstallOption) string {
	tools := miseTools(opt)
	specs := make([]string, 0, len(tools))
	for _, tool := range tools {
		specs = append(specs, miseToolKey(tool)+miseToolOptions(tool)+miseToolVersion(tool))
	}
	return strings.Join(specs, " ")
}

// miseRemovedTools returns the tool keys uninstall removes: every tool not
// marked keep_on_uninstall.
func miseRemovedTools(opt types.InstallOption) string {
	var keys []string
	for _, tool := range miseTools(opt) {
		if keep, _ := tool["keep_on_uninstall"].(bool); !keep {
			keys = append(keys, miseToolKey(tool))
		}
	}
	return strings.Join(keys, " ")
}

func miseTools(opt types.InstallOption) []map[string]any {
	raw, _ := opt.Config["tools"].([]any)
	tools := make([]map[string]any, 0, len(raw))
	for _, entry := range raw {
		if tool, ok := entry.(map[string]any); ok {
			tools = append(tools, tool)
		}
	}
	return tools
}

func miseToolKey(tool map[string]any) string {
	name := fmt.Sprint(tool["tool"])
	if backend, ok := tool["backend"].(string); ok && backend != "" {
		return backend + ":" + name
	}
	return name
}

func miseToolOptions(tool map[string]any) string {
	opts, _ := tool["backend_options"].(map[string]any)
	if len(opts) == 0 {
		return ""
	}
	keys := make([]string, 0, len(opts))
	for k := range opts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, fmt.Sprintf("%s=%v", k, opts[k]))
	}
	return "[" + strings.Join(pairs, ",") + "]"
}

func miseToolVersion(tool map[string]any) string {
	if version, ok := tool["version"]; ok && fmt.Sprint(version) != "" {
		return "@" + fmt.Sprint(version)
	}
	return ""
}
