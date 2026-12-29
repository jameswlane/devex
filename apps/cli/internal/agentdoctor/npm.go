package agentdoctor

import (
	"context"
	"path/filepath"
	"strings"
)

// npmModulesCache finds npm's global node_modules folder at most once per Check.
type npmModulesCache struct {
	resolved bool
	dir      string
}

// globalModules returns the folder npm installs global packages in, or "" when
// npm's global prefix is unknown.
func (c *npmModulesCache) globalModules(ctx context.Context, probe Probe) string {
	if c.resolved {
		return c.dir
	}
	c.resolved = true
	prefix := npmGlobalPrefix(ctx, probe)
	if !filepath.IsAbs(prefix) {
		return ""
	}
	c.dir = filepath.Join(prefix, "lib", "node_modules")
	if probe.GOOS == "windows" {
		c.dir = filepath.Join(prefix, "node_modules")
	}
	if resolved, err := probe.EvalSymlinks(c.dir); err == nil && resolved != "" {
		c.dir = filepath.Clean(resolved)
	}
	return c.dir
}

func npmGlobalPrefix(ctx context.Context, probe Probe) string {
	// npm reads both spellings, and they win over every npmrc file.
	for _, key := range []string{"NPM_CONFIG_PREFIX", "npm_config_prefix"} {
		if prefix := strings.TrimSpace(probe.Getenv(key)); prefix != "" {
			return prefix
		}
	}
	npm, ok := FindBinary(probe, "npm")
	if !ok {
		return ""
	}
	cmdCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	out, err := probe.Run(cmdCtx, npm, "prefix", "-g")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// classifyNodeModules tells npm's global packages from the copies a project
// keeps in its own node_modules. Other folders named node_modules, such as those
// of another Node.js version, are neither: npm uninstall -g doesn't reach them.
func classifyNodeModules(ctx context.Context, probe Probe, cache *npmModulesCache, matches []PathMatch) {
	for i := range matches {
		m := &matches[i]
		if isUnderNodeModules(m.RealPath) {
			if global := cache.globalModules(ctx, probe); global != "" && isBelow(global, m.RealPath) {
				m.IsNPMGlobal = true
				continue
			}
		}
		bin := filepath.Dir(m.Path)
		if modules := filepath.Dir(bin); filepath.Base(bin) == ".bin" && filepath.Base(modules) == "node_modules" {
			m.ProjectDir = filepath.Dir(modules)
		}
	}
}

func isBelow(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}
