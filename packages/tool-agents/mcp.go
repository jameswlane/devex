package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/tailscale/hujson"
)

var (
	mcpServerNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,63}$`)
	mcpEnvVarNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	mcpEnvRefRe     = regexp.MustCompile(`^\$\{env:([A-Za-z_][A-Za-z0-9_]*)\}$`)
	mcpHeaderNameRe = regexp.MustCompile(`^[!#$%&'*+\-.^_` + "`" + `|~0-9A-Za-z]+$`)

	claudeNativeRefRe   = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*(?::-)?\}$`)
	geminiNativeRefRe   = regexp.MustCompile(`^(?:\$\{[A-Za-z_][A-Za-z0-9_]*\}|\$[A-Za-z_][A-Za-z0-9_]*|%[A-Za-z_][A-Za-z0-9_]*%)$`)
	opencodeNativeRefRe = regexp.MustCompile(`^\{env:[A-Za-z_][A-Za-z0-9_]*\}$`)

	secretArgFlags = map[string]bool{
		"--token":        true,
		"--api-key":      true,
		"--apikey":       true,
		"--password":     true,
		"--secret":       true,
		"--auth-token":   true,
		"--access-token": true,
	}

	secretPATRe    = regexp.MustCompile(`(^|[^A-Z0-9])PAT([^A-Z0-9]|$)`)
	secretValueRes = []*regexp.Regexp{
		regexp.MustCompile(`(?:^|[^A-Za-z0-9_])((?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9_]{6,})`),
		regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(github_pat_[A-Za-z0-9_]{6,})`),
		regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(glpat-[A-Za-z0-9_-]{6,})`),
		regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(sk-ant-[A-Za-z0-9_-]{6,})`),
		regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(sk-[A-Za-z0-9_-]{12,})`),
		regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(xox[abposr]-[A-Za-z0-9-]{6,})`),
		regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(AKIA[0-9A-Z]{16})(?:[^0-9A-Z]|$)`),
		regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(AIza[0-9A-Za-z_-]{16,})`),
	}
	bearerTokenRe         = regexp.MustCompile(`(?i)(?:^|\s)Bearer\s+(\S+)`)
	diffBearerTokenRe     = regexp.MustCompile(`(?i)(?:^|[\s"'])Bearer\s+(\$\{[^}\s"']+\}|\{env:[^}\s"']+\}|[^\s"',}\]]+)`)
	diffJSONKVRe          = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"(\s*:\s*)"((?:[^"\\]|\\.)*)"`)
	diffTOMLKVRe          = regexp.MustCompile(`(?:"((?:[^"\\]|\\.)*)"|'([^']*)'|([A-Za-z0-9_-]+))(\s*=\s*)(?:"((?:[^"\\]|\\.)*)"|'([^']*)')`)
	diffURLUserinfoRe     = regexp.MustCompile(`(https?://)([^/\s"'@]+)(@)`)
	diffURLQueryParamRe   = regexp.MustCompile(`([?&])([A-Za-z0-9_.%+-]+)=([^&#\s"']+)`)
	diffHeaderLineRe      = regexp.MustCompile("^\\s*([!#$%&'*+\\-.^_`|~0-9A-Za-z]+):\\s*(\\S.*)$")
	diffSecretArgFlagEqRe = regexp.MustCompile(`(?i)(--(?:token|api-key|apikey|password|secret|auth-token|access-token)=)(\$\{[^}\s"']+\}|\{env:[^}\s"']+\}|[^\s"',}\]]+)`)
)

// MCPDiffPlan describes a diff preview for an agent's MCP configuration managed
// via CLI (currently Claude Code's ~/.claude.json mcpServers section).
type MCPDiffPlan struct {
	Agent  string
	Path   string
	Action fileAction
	Before string
	After  string
	Exists bool
	Mode   uint32
}

// MCPCommandAction represents one CLI command to run during apply (e.g.
// `claude mcp remove` or `claude mcp add-json`).
type MCPCommandAction struct {
	ServerName string
	Kind       string // "remove" or "add"
	Binary     string
	Args       []string
	BeforeHash string
	AfterHash  string
}

func validateMCPServers(servers []MCPServerSpec) error {
	seen := make(map[string]bool, len(servers))
	for i, srv := range servers {
		label := srv.Name
		if label == "" {
			label = fmt.Sprintf("#%d", i)
		}
		if !mcpServerNameRe.MatchString(srv.Name) {
			return fmt.Errorf("mcp_servers[%d]: name %q must match ^[A-Za-z0-9_][A-Za-z0-9_-]{0,63}$", i, srv.Name)
		}
		if seen[srv.Name] {
			return fmt.Errorf("mcp_servers[%d]: duplicate MCP server name %q", i, srv.Name)
		}
		seen[srv.Name] = true

		switch srv.Transport {
		case MCPTransportStdio:
			if err := validateStdioServer(srv, label); err != nil {
				return err
			}
		case MCPTransportHTTP:
			if err := validateHTTPServer(srv, label); err != nil {
				return err
			}
		default:
			return fmt.Errorf("mcp_servers[%q]: unsupported transport %q (supported: %s, %s)", label, srv.Transport, MCPTransportStdio, MCPTransportHTTP)
		}
	}
	return nil
}

func validateStdioServer(srv MCPServerSpec, label string) error {
	if strings.TrimSpace(srv.Command) == "" || hasControlChars(srv.Command) {
		return fmt.Errorf("mcp_servers[%q].command: must be a non-empty single-line string without control characters", label)
	}
	if srv.URL != "" {
		return fmt.Errorf("mcp_servers[%q].url: must not be set for stdio transport", label)
	}
	if len(srv.Headers) > 0 {
		return fmt.Errorf("mcp_servers[%q].headers: must not be set for stdio transport", label)
	}
	for i := 0; i < len(srv.Args); i++ {
		arg := srv.Args[i]
		if hasControlChars(arg) {
			return fmt.Errorf("mcp_servers[%q].args[%d]: must not contain control characters", label, i)
		}
		if flagPart, valPart, hasEq := strings.Cut(arg, "="); hasEq && secretArgFlags[strings.ToLower(flagPart)] && strings.TrimSpace(valPart) != "" {
			return fmt.Errorf("mcp_servers[%q].args[%d]: passes a secret via %s; pass secrets via env references (${env:VAR_NAME}) in env instead", label, i, flagPart)
		}
		if secretArgFlags[strings.ToLower(arg)] && i+1 < len(srv.Args) && strings.TrimSpace(srv.Args[i+1]) != "" {
			if hasControlChars(srv.Args[i+1]) {
				return fmt.Errorf("mcp_servers[%q].args[%d]: must not contain control characters", label, i+1)
			}
			return fmt.Errorf("mcp_servers[%q].args[%d]: passes a secret via %s; pass secrets via env references (${env:VAR_NAME}) in env instead", label, i+1, arg)
		}
		if looksLikeSecretValue(arg, nil) {
			return fmt.Errorf("mcp_servers[%q].args[%d]: appears to contain a literal secret; pass secrets via env references (${env:VAR_NAME}) instead", label, i)
		}
	}
	for _, k := range sortedMapKeys(srv.Env) {
		v := srv.Env[k]
		if !mcpEnvVarNameRe.MatchString(k) || hasControlChars(k) {
			return fmt.Errorf("mcp_servers[%q].env.%s: invalid environment variable name", label, k)
		}
		if hasControlChars(v) {
			return fmt.Errorf("mcp_servers[%q].env.%s: must not contain control characters", label, k)
		}
		if err := validateSecretPolicyValue(label, "env."+k, k, v, false); err != nil {
			return err
		}
	}
	return nil
}

func validateHTTPServer(srv MCPServerSpec, label string) error {
	if srv.Command != "" {
		return fmt.Errorf("mcp_servers[%q].command: must not be set for http transport", label)
	}
	if len(srv.Args) > 0 {
		return fmt.Errorf("mcp_servers[%q].args: must not be set for http transport", label)
	}
	if len(srv.Env) > 0 {
		return fmt.Errorf("mcp_servers[%q].env: must not be set for http transport", label)
	}
	if strings.TrimSpace(srv.URL) == "" || hasControlChars(srv.URL) {
		return fmt.Errorf("mcp_servers[%q].url: requires a valid http(s) URL without control characters", label)
	}
	parsed, err := url.Parse(srv.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("mcp_servers[%q].url: must be a valid http or https URL with a host", label)
	}
	if parsed.User != nil {
		return fmt.Errorf("mcp_servers[%q].url: must not contain embedded credentials; use headers with ${env:VAR_NAME} instead", label)
	}
	query, qErr := url.ParseQuery(parsed.RawQuery)
	if qErr != nil {
		return fmt.Errorf("mcp_servers[%q].url: query string is malformed; use headers with ${env:VAR_NAME} for credentials", label)
	}
	for _, qk := range sortedQueryKeys(query) {
		for _, qv := range query[qk] {
			if (isSecretKey(qk) && strings.TrimSpace(qv) != "") || looksLikeSecretValue(qv, nil) {
				return fmt.Errorf("mcp_servers[%q].url: query parameter %q appears to contain a literal secret; use headers with ${env:VAR_NAME} instead", label, qk)
			}
		}
	}
	for _, k := range sortedMapKeys(srv.Headers) {
		v := srv.Headers[k]
		if !mcpHeaderNameRe.MatchString(k) || hasControlChars(k) {
			return fmt.Errorf("mcp_servers[%q].headers.%s: invalid HTTP header name", label, k)
		}
		if hasControlChars(v) {
			return fmt.Errorf("mcp_servers[%q].headers.%s: must not contain control characters", label, k)
		}
		if err := validateSecretPolicyValue(label, "headers."+k, k, v, strings.EqualFold(k, "Authorization")); err != nil {
			return err
		}
	}
	return nil
}

func validateSecretPolicyValue(serverName, fieldName, key, val string, allowBearerRef bool) error {
	if strings.Contains(val, "${keyring:") {
		return fmt.Errorf("mcp_servers[%q].%s: keyring references are not supported in v1; use ${env:VAR_NAME} instead", serverName, fieldName)
	}
	if _, ok := parseEnvRef(val); ok {
		return nil
	}
	if allowBearerRef {
		if _, ok := parseBearerEnvRef(val); ok {
			return nil
		}
	}
	if strings.Contains(val, "${env:") {
		return fmt.Errorf("mcp_servers[%q].%s: invalid environment variable reference; use ${env:VAR_NAME} (or \"Bearer ${env:VAR_NAME}\" for Authorization)", serverName, fieldName)
	}
	if isSecretKey(key) {
		return fmt.Errorf("mcp_servers[%q].%s: looks like a secret and must use an environment variable reference (${env:VAR_NAME}), not a literal value", serverName, fieldName)
	}
	if looksLikeSecretValue(val, nil) {
		return fmt.Errorf("mcp_servers[%q].%s: appears to contain a literal secret; use an environment variable reference (${env:VAR_NAME}) instead", serverName, fieldName)
	}
	return nil
}

func parseEnvRef(val string) (string, bool) {
	m := mcpEnvRefRe.FindStringSubmatch(val)
	if len(m) != 2 {
		return "", false
	}
	return m[1], true
}

func parseBearerEnvRef(val string) (string, bool) {
	if !strings.HasPrefix(val, "Bearer ") {
		return "", false
	}
	return parseEnvRef(strings.TrimPrefix(val, "Bearer "))
}

func isSecretKey(key string) bool {
	upper := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(key)), "-", "_")
	if upper == "" {
		return false
	}
	for _, needle := range []string{
		"TOKEN",
		"SECRET",
		"PASSWORD",
		"PASSWD",
		"API_KEY",
		"APIKEY",
		"ACCESS_KEY",
		"PRIVATE_KEY",
		"CREDENTIAL",
		"AUTHORIZATION",
		"AUTH_TOKEN",
		"COOKIE",
	} {
		if strings.Contains(upper, needle) {
			return true
		}
	}
	if secretPATRe.MatchString(upper) {
		return true
	}
	return hasSecretAuthToken(upper)
}

func hasSecretAuthToken(upper string) bool {
	tokens := strings.Split(upper, "_")
	for i, tok := range tokens {
		if tok != "AUTH" {
			continue
		}
		if i+1 < len(tokens) {
			switch tokens[i+1] {
			case "MODE", "TYPE", "METHOD", "PROVIDER", "URL", "ENABLED", "DISABLED":
				continue
			}
		}
		return true
	}
	return false
}

func looksLikeSecretValue(val string, isNativeRef func(string) bool) bool {
	for _, re := range secretValueRes {
		if re.MatchString(val) {
			return true
		}
	}
	for _, m := range bearerTokenRe.FindAllStringSubmatch(val, -1) {
		if len(m) >= 2 {
			tok := m[1]
			if _, ok := parseEnvRef(tok); ok {
				continue
			}
			if isNativeRef != nil && isNativeRef(tok) {
				continue
			}
			return true
		}
	}
	return false
}

func isSafeNativeValue(val string, allowBearer bool, isNativeRef func(string) bool) bool {
	if isNativeRef == nil {
		return false
	}
	if isNativeRef(val) {
		return true
	}
	if allowBearer && strings.HasPrefix(val, "Bearer ") && isNativeRef(strings.TrimPrefix(val, "Bearer ")) {
		return true
	}
	return false
}

// nativeRefMatcher returns the reference forms the agent expands, or nil for
// Codex, which reads every value literally.
func nativeRefMatcher(agent string) func(string) bool {
	switch agent {
	case AgentClaude:
		return claudeNativeRefRe.MatchString
	case AgentGemini:
		return geminiNativeRefRe.MatchString
	case AgentOpenCode:
		return opencodeNativeRefRe.MatchString
	default:
		return nil
	}
}

// isScannedKVSecret is the rule for env, header and URL query values.
func isScannedKVSecret(key, val string, allowBearer bool, isNativeRef func(string) bool) bool {
	if isSafeNativeValue(val, allowBearer, isNativeRef) {
		return false
	}
	return (isSecretKey(key) && strings.TrimSpace(val) != "") || looksLikeSecretValue(val, isNativeRef)
}

func formatSecretWarning(agent, serverName, field, path string) string {
	return fmt.Sprintf("warning: %s MCP server %q field %s in %s appears to contain a literal secret; replace it with an environment variable reference", agent, serverName, field, path)
}

func scanURLForSecretWarnings(agent, serverName, fieldName, rawURL, path string, isNativeRef func(string) bool) []string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil
	}
	var warnings []string
	if parsed.User != nil {
		warnings = append(warnings, formatSecretWarning(agent, serverName, fieldName, path))
	}
	query := parsed.Query()
	for _, qk := range sortedQueryKeys(query) {
		for _, qv := range query[qk] {
			if isScannedKVSecret(qk, qv, false, isNativeRef) {
				warnings = append(warnings, formatSecretWarning(agent, serverName, fieldName+".query."+qk, path))
				break
			}
		}
	}
	return warnings
}

func scanJSONMCPServers(agent, path string, serversObj *jsonObject, isNativeRef func(string) bool) []string {
	if serversObj == nil {
		return nil
	}
	var warnings []string
	names := make([]string, 0, len(serversObj.Entries))
	byName := make(map[string]*jsonObject, len(serversObj.Entries))
	for _, entry := range serversObj.Entries {
		if obj, ok := entry.Value.(*jsonObject); ok {
			names = append(names, entry.Key)
			byName[entry.Key] = obj
		}
	}
	sort.Strings(names)
	for _, srvName := range names {
		obj := byName[srvName]
		for _, envKey := range []string{"env", "environment"} {
			if rawEnv, ok := obj.Get(envKey); ok {
				if envObj, isObj := rawEnv.(*jsonObject); isObj {
					warnings = append(warnings, scanJSONKVMap(agent, srvName, envKey, path, envObj, false, isNativeRef)...)
				}
			}
		}
		if rawHdrs, ok := obj.Get("headers"); ok {
			if hdrObj, isObj := rawHdrs.(*jsonObject); isObj {
				warnings = append(warnings, scanJSONKVMap(agent, srvName, "headers", path, hdrObj, true, isNativeRef)...)
			}
		}
		for _, argField := range []string{"args", "command"} {
			if rawArr, ok := obj.Get(argField); ok {
				if arr, isArr := rawArr.(*jsonArray); isArr {
					argStrings := make([]string, len(arr.Items))
					isStr := make([]bool, len(arr.Items))
					for i, item := range arr.Items {
						if raw, isRaw := item.(jsonRaw); isRaw {
							if s, ok := raw.asString(); ok {
								argStrings[i] = s
								isStr[i] = true
							}
						}
					}
					for _, idx := range scanArgSliceForSecrets(argStrings, isStr, isNativeRef) {
						warnings = append(warnings, formatSecretWarning(agent, srvName, fmt.Sprintf("%s[%d]", argField, idx), path))
					}
				}
			}
		}
		for _, urlField := range []string{"url", "httpUrl"} {
			if rawURL, ok := obj.Get(urlField); ok {
				if raw, isRaw := rawURL.(jsonRaw); isRaw {
					if s, isStr := raw.asString(); isStr {
						warnings = append(warnings, scanURLForSecretWarnings(agent, srvName, urlField, s, path, isNativeRef)...)
					}
				}
			}
		}
	}
	return warnings
}

func scanJSONKVMap(agent, srvName, section, path string, kv *jsonObject, isHeaders bool, isNativeRef func(string) bool) []string {
	keys := make([]string, 0, len(kv.Entries))
	vals := make(map[string]string, len(kv.Entries))
	for _, e := range kv.Entries {
		if raw, ok := e.Value.(jsonRaw); ok {
			if s, isStr := raw.asString(); isStr {
				keys = append(keys, e.Key)
				vals[e.Key] = s
			}
		}
	}
	sort.Strings(keys)
	var warnings []string
	for _, k := range keys {
		allowBearer := isHeaders && strings.EqualFold(k, "Authorization")
		if isScannedKVSecret(k, vals[k], allowBearer, isNativeRef) {
			warnings = append(warnings, formatSecretWarning(agent, srvName, section+"."+k, path))
		}
	}
	return warnings
}

func scanCodexMCPServers(path string, parsed map[string]any) []string {
	rawServers, ok := parsed["mcp_servers"]
	if !ok {
		return nil
	}
	serversMap, ok := rawServers.(map[string]any)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(serversMap))
	for k := range serversMap {
		names = append(names, k)
	}
	sort.Strings(names)

	var warnings []string
	for _, srvName := range names {
		tbl, ok := serversMap[srvName].(map[string]any)
		if !ok {
			continue
		}
		// Codex does not expand env references inside `env` or `http_headers`;
		// any secret-looking key or secret-shaped value there is a literal secret.
		for _, section := range []string{"env", "http_headers"} {
			rawMap, ok := tbl[section].(map[string]any)
			if !ok {
				continue
			}
			keys := make([]string, 0, len(rawMap))
			for k := range rawMap {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				v, isStr := rawMap[k].(string)
				if !isStr {
					continue
				}
				if isScannedKVSecret(k, v, false, nil) {
					warnings = append(warnings, formatSecretWarning(AgentCodex, srvName, section+"."+k, path))
				}
			}
		}
		if rawArgs, ok := tbl["args"].([]any); ok {
			argStrings := make([]string, len(rawArgs))
			isStr := make([]bool, len(rawArgs))
			for i, item := range rawArgs {
				if s, ok := item.(string); ok {
					argStrings[i] = s
					isStr[i] = true
				}
			}
			for _, idx := range scanArgSliceForSecrets(argStrings, isStr, nil) {
				warnings = append(warnings, formatSecretWarning(AgentCodex, srvName, fmt.Sprintf("args[%d]", idx), path))
			}
		}
		if rawURL, ok := tbl["url"].(string); ok {
			warnings = append(warnings, scanURLForSecretWarnings(AgentCodex, srvName, "url", rawURL, path, nil)...)
		}
	}
	return warnings
}

func scanArgSliceForSecrets(args []string, isStr []bool, isNativeRef func(string) bool) []int {
	var indices []int
	for i := 0; i < len(args); i++ {
		if !isStr[i] {
			continue
		}
		s := args[i]
		if flagPart, valPart, hasEq := strings.Cut(s, "="); hasEq && secretArgFlags[strings.ToLower(flagPart)] && strings.TrimSpace(valPart) != "" {
			if !isSafeNativeValue(valPart, false, isNativeRef) {
				indices = append(indices, i)
			}
			continue
		}
		if secretArgFlags[strings.ToLower(s)] && i+1 < len(args) && isStr[i+1] && strings.TrimSpace(args[i+1]) != "" {
			if !isSafeNativeValue(args[i+1], false, isNativeRef) {
				indices = append(indices, i+1)
			}
			i++
			continue
		}
		if !isSafeNativeValue(s, false, isNativeRef) && looksLikeSecretValue(s, isNativeRef) {
			indices = append(indices, i)
		}
	}
	return indices
}

func isAnyEnvRef(s string) bool {
	if _, ok := parseEnvRef(s); ok {
		return true
	}
	return claudeNativeRefRe.MatchString(s) ||
		geminiNativeRefRe.MatchString(s) ||
		opencodeNativeRefRe.MatchString(s)
}

// nonScannedRefMatcher is for text the scanner does not read, where
// ${env:NAME} also clearly names a variable.
func nonScannedRefMatcher(agent string) func(string) bool {
	native := nativeRefMatcher(agent)
	return func(s string) bool {
		if _, ok := parseEnvRef(s); ok {
			return true
		}
		return native != nil && native(s)
	}
}

type diffFileKind int

const (
	diffKindPlain diffFileKind = iota
	diffKindJSON
	diffKindTOML
)

func diffFileKindForPath(path string) diffFileKind {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json", ".jsonc":
		return diffKindJSON
	case ".toml":
		return diffKindTOML
	default:
		return diffKindPlain
	}
}

// redactDiffContentFor replaces detected secrets in diff display content with
// "***". JSON and TOML are judged on decoded keys and values with the agent's
// own reference forms, as the secret scanner does; other files, and content
// that does not parse, are matched as text. Written files never go through it.
func redactDiffContentFor(content string, kind diffFileKind, agent string) string {
	isRef := isAnyEnvRef
	switch kind {
	case diffKindJSON:
		if redacted, ok := redactDiffJSON(content, agent); ok {
			return redacted
		}
		isRef = nonScannedRefMatcher(agent)
	case diffKindTOML:
		if redacted, ok := redactDiffTOML(content, agent); ok {
			return redacted
		}
		isRef = nonScannedRefMatcher(agent)
	}
	return redactDiffLines(redactDiffSecretArgArrays(content, isRef), isRef)
}

func redactDiffLines(content string, isRef func(string) bool) string {
	lines := splitLinesPreserve(content)
	for i, line := range lines {
		lines[i] = redactDiffLine(line, isRef)
	}
	return strings.Join(lines, "")
}

type diffStringEdit struct {
	start int
	end   int
	repl  string
}

type diffArrayElem struct {
	isStr      bool
	val        string
	innerStart int
	innerEnd   int
}

// scannedField returns the MCP server field that the secret scanner reads the
// string at path from, or "" when it does not read it.
func scannedField(path []string, agent string) string {
	var roots [][]string
	fields := []string{"env", "environment", "headers"}
	lists := []string{"args", "command", "url", "httpUrl"}
	switch agent {
	case AgentClaude: // The MCP preview is the server map without its parent key.
		roots = [][]string{{"mcpServers"}, {}}
	case AgentGemini:
		roots = [][]string{{"mcpServers"}}
	case AgentOpenCode:
		roots = [][]string{{"mcp"}, {"mcp", "servers"}}
	case AgentCodex:
		roots = [][]string{{"mcp_servers"}}
		fields = []string{"env", "http_headers"}
		lists = []string{"args", "url"}
	}
	for _, root := range roots {
		if len(path) < len(root)+2 || !slices.Equal(path[:len(root)], root) {
			continue
		}
		server := path[len(root):]
		if len(server) == 2 && slices.Contains(lists, server[1]) || len(server) == 3 && slices.Contains(fields, server[1]) {
			return server[1]
		}
	}
	return ""
}

// isCodexEnvVarNamePath reports whether the string at path holds the name of an
// environment variable rather than a value.
func isCodexEnvVarNamePath(path []string) bool {
	switch len(path) {
	case 3:
		return path[0] == "mcp_servers" && path[2] == "bearer_token_env_var"
	case 4:
		return (path[0] == "mcp_servers" || path[0] == "model_providers") && path[2] == "env_http_headers"
	default:
		return false
	}
}

func concatPath(base []string, extra ...string) []string {
	return append(slices.Clone(base), extra...)
}

func redactDiffCommentSpan(content string, start, end int, agent string, edits *[]diffStringEdit) {
	raw := content[start:end]
	if repl := redactDiffLines(raw, nonScannedRefMatcher(agent)); repl != raw {
		*edits = append(*edits, diffStringEdit{start: start, end: end, repl: repl})
	}
}

func redactDiffKey(content string, start, end int, key, agent string, edits *[]diffStringEdit) {
	isRef := nonScannedRefMatcher(agent)
	raw := content[start:end]
	if repl := redactStringText(raw, key, isRef, isRef); repl != raw {
		*edits = append(*edits, diffStringEdit{start: start, end: end, repl: repl})
	}
}

func redactDiffScalarString(content string, start, end int, val string, path []string, agent string, edits *[]diffStringEdit) {
	var key string
	if len(path) > 0 {
		key = path[len(path)-1]
	}
	textRef := nonScannedRefMatcher(agent)
	queryRef := textRef
	isAuth := strings.EqualFold(key, "Authorization")
	var isSafe bool
	if field := scannedField(path, agent); field != "" {
		native := nativeRefMatcher(agent)
		isSafe = isSafeNativeValue(val, isAuth && field == "headers", native)
		if field == "url" || field == "httpUrl" {
			queryRef = native
		}
	} else {
		isSafe = isSafeTextValue(val, isAuth, textRef)
	}
	if isSafe {
		return
	}
	raw := content[start:end]
	repl := "***"
	if !isSecretKey(key) || strings.TrimSpace(val) == "" || agent == AgentCodex && isCodexEnvVarNamePath(path) {
		repl = redactStringText(raw, val, textRef, queryRef)
	}
	if repl != raw {
		*edits = append(*edits, diffStringEdit{start: start, end: end, repl: repl})
	}
}

func redactDiffArrayElems(content string, elems []diffArrayElem, path []string, agent string, edits *[]diffStringEdit) {
	textRef := nonScannedRefMatcher(agent)
	argRef := textRef
	if scannedField(path, agent) != "" {
		argRef = nativeRefMatcher(agent)
	}
	redacted := redactSecretArgElems(content, elems, argRef, edits)
	for i, el := range elems {
		if !el.isStr || redacted[i] {
			continue
		}
		raw := content[el.innerStart:el.innerEnd]
		if repl := redactStringText(raw, el.val, textRef, textRef); repl != raw {
			*edits = append(*edits, diffStringEdit{start: el.innerStart, end: el.innerEnd, repl: repl})
		}
	}
}

// redactSecretArgElems redacts `--flag=literal` elements and the element after
// a secret flag, and returns their indices. Secrets elsewhere in an element are
// left to the text redaction.
func redactSecretArgElems(content string, elems []diffArrayElem, isRef func(string) bool, edits *[]diffStringEdit) map[int]bool {
	args := make([]string, len(elems))
	isStr := make([]bool, len(elems))
	for i, el := range elems {
		args[i], isStr[i] = el.val, el.isStr
	}
	redacted := map[int]bool{}
	for _, i := range scanArgSliceForSecrets(args, isStr, isRef) {
		el := elems[i]
		start := el.innerStart
		if flag, _, hasEq := strings.Cut(el.val, "="); hasEq && secretArgFlags[strings.ToLower(flag)] {
			// An escaped `=` or flag has no raw prefix to keep.
			if strings.HasPrefix(content[start:el.innerEnd], flag+"=") {
				start += len(flag) + 1
			}
		} else if i == 0 || !isStr[i-1] || !secretArgFlags[strings.ToLower(args[i-1])] {
			continue
		}
		*edits = append(*edits, diffStringEdit{start: start, end: el.innerEnd, repl: "***"})
		redacted[i] = true
	}
	return redacted
}

func redactDiffJSON(content, agent string) (string, bool) {
	// hujson requires a newline after a final line comment; JSONC does not.
	src := content + "\n"
	ast, err := hujson.Parse([]byte(src))
	if err != nil {
		return "", false
	}
	var edits []diffStringEdit
	for v := range ast.All() {
		redactDiffCommentSpan(src, v.StartOffset-len(v.BeforeExtra), v.StartOffset, agent, &edits)
		redactDiffCommentSpan(src, v.EndOffset, v.EndOffset+len(v.AfterExtra), agent, &edits)
		var beforeClose hujson.Extra
		switch node := v.Value.(type) {
		case *hujson.Object:
			beforeClose = node.AfterExtra
		case *hujson.Array:
			beforeClose = node.AfterExtra
		}
		redactDiffCommentSpan(src, v.EndOffset-1-len(beforeClose), v.EndOffset-1, agent, &edits)
	}
	redactDiffJSONValue(src, ast, nil, agent, &edits)
	return strings.TrimSuffix(applyDiffStringEdits(src, edits), "\n"), true
}

func redactDiffJSONValue(src string, v hujson.Value, path []string, agent string, edits *[]diffStringEdit) {
	decode := func(v hujson.Value) (string, bool) {
		return jsonRaw{Raw: src[v.StartOffset:v.EndOffset]}.asString()
	}
	switch node := v.Value.(type) {
	case *hujson.Object:
		for _, m := range node.Members {
			key, _ := decode(m.Name)
			redactDiffKey(src, m.Name.StartOffset+1, m.Name.EndOffset-1, key, agent, edits)
			redactDiffJSONValue(src, m.Value, concatPath(path, key), agent, edits)
		}
	case *hujson.Array:
		elems := make([]diffArrayElem, len(node.Elements))
		for i, el := range node.Elements {
			if val, ok := decode(el); ok {
				elems[i] = diffArrayElem{isStr: true, val: val, innerStart: el.StartOffset + 1, innerEnd: el.EndOffset - 1}
			} else {
				redactDiffJSONValue(src, el, concatPath(path, ""), agent, edits)
			}
		}
		redactDiffArrayElems(src, elems, path, agent, edits)
	default:
		if val, ok := decode(v); ok {
			redactDiffScalarString(src, v.StartOffset+1, v.EndOffset-1, val, path, agent, edits)
		}
	}
}

func redactDiffTOML(content, agent string) (string, bool) {
	w := tomlDiffWalker{src: content, agent: agent}
	if !w.walk() {
		return "", false
	}
	return applyDiffStringEdits(content, w.edits), true
}

// tomlDiffWalker walks TOML source, because the decoder reports no positions. It
// stops with false on anything it cannot read, and the caller falls back.
type tomlDiffWalker struct {
	src   string
	pos   int
	agent string
	edits []diffStringEdit
}

func (w *tomlDiffWalker) walk() bool {
	if strings.HasPrefix(w.src, "\xef\xbb\xbf") {
		w.pos = 3
	}
	var tablePath []string
	for {
		w.skipWSAndComments(true)
		if w.pos >= len(w.src) {
			return true
		}
		if w.src[w.pos] == '[' {
			open, closing := "[", "]"
			if strings.HasPrefix(w.src[w.pos:], "[[") {
				open, closing = "[[", "]]"
			}
			w.pos += len(open)
			hdrPath, ok := w.scanDottedKey()
			if !ok || !strings.HasPrefix(w.src[w.pos:], closing) {
				return false
			}
			w.pos += len(closing)
			if !w.expectLineEnd() {
				return false
			}
			tablePath = hdrPath
			continue
		}
		if !w.walkKeyValue(tablePath) || !w.expectLineEnd() {
			return false
		}
	}
}

func (w *tomlDiffWalker) skipBlanks() {
	for w.pos < len(w.src) && (w.src[w.pos] == ' ' || w.src[w.pos] == '\t') {
		w.pos++
	}
}

func (w *tomlDiffWalker) skipWSAndComments(allowNewlines bool) {
	for w.pos < len(w.src) {
		switch w.src[w.pos] {
		case ' ', '\t':
			w.pos++
		case '\r', '\n':
			if !allowNewlines {
				return
			}
			w.pos++
		case '#':
			start := w.pos
			w.pos = skipToEndOfLine(w.src, w.pos)
			redactDiffCommentSpan(w.src, start, w.pos, w.agent, &w.edits)
		default:
			return
		}
	}
}

func (w *tomlDiffWalker) expectLineEnd() bool {
	w.skipWSAndComments(false)
	return w.pos >= len(w.src) || w.src[w.pos] == '\r' || w.src[w.pos] == '\n'
}

func (w *tomlDiffWalker) scanDottedKey() ([]string, bool) {
	var parts []string
	for {
		w.skipBlanks()
		if w.pos >= len(w.src) {
			return nil, false
		}
		ch := w.src[w.pos]
		switch {
		case ch == '"' || ch == '\'':
			if strings.HasPrefix(w.src[w.pos:], `"""`) || strings.HasPrefix(w.src[w.pos:], `'''`) {
				return nil, false
			}
			val, innerStart, innerEnd, next, ok := scanQuotedString(w.src, w.pos)
			if !ok {
				return nil, false
			}
			redactDiffKey(w.src, innerStart, innerEnd, val, w.agent, &w.edits)
			parts = append(parts, val)
			w.pos = next
		case isBareTOMLKeyByte(ch):
			start := w.pos
			for w.pos < len(w.src) && isBareTOMLKeyByte(w.src[w.pos]) {
				w.pos++
			}
			raw := w.src[start:w.pos]
			redactDiffKey(w.src, start, w.pos, raw, w.agent, &w.edits)
			parts = append(parts, raw)
		default:
			return nil, false
		}
		w.skipBlanks()
		if w.pos < len(w.src) && w.src[w.pos] == '.' {
			w.pos++
			continue
		}
		return parts, len(parts) > 0
	}
}

func (w *tomlDiffWalker) walkKeyValue(table []string) bool {
	keyPath, ok := w.scanDottedKey()
	if !ok || w.pos >= len(w.src) || w.src[w.pos] != '=' {
		return false
	}
	w.pos++
	w.skipBlanks()
	return w.walkValue(concatPath(table, keyPath...))
}

func (w *tomlDiffWalker) walkValue(path []string) bool {
	if w.pos >= len(w.src) {
		return false
	}
	switch w.src[w.pos] {
	case '"', '\'':
		val, innerStart, innerEnd, next, ok := scanQuotedString(w.src, w.pos)
		if !ok {
			return false
		}
		redactDiffScalarString(w.src, innerStart, innerEnd, val, path, w.agent, &w.edits)
		w.pos = next
		return true
	case '{':
		return w.walkInlineTable(path)
	case '[':
		return w.walkArray(path)
	default:
		return w.skipBareScalar()
	}
}

func (w *tomlDiffWalker) walkInlineTable(path []string) bool {
	w.pos++
	for {
		w.skipWSAndComments(true)
		if w.pos >= len(w.src) {
			return false
		}
		if w.src[w.pos] == '}' {
			w.pos++
			return true
		}
		if !w.walkKeyValue(path) {
			return false
		}
		w.skipWSAndComments(true)
		if w.pos >= len(w.src) {
			return false
		}
		switch w.src[w.pos] {
		case ',':
			w.pos++
		case '}':
			w.pos++
			return true
		default:
			return false
		}
	}
}

func (w *tomlDiffWalker) walkArray(path []string) bool {
	w.pos++
	var elems []diffArrayElem
	for {
		w.skipWSAndComments(true)
		if w.pos >= len(w.src) {
			return false
		}
		if w.src[w.pos] == ']' {
			break
		}
		if w.src[w.pos] == '"' || w.src[w.pos] == '\'' {
			val, innerStart, innerEnd, next, ok := scanQuotedString(w.src, w.pos)
			if !ok {
				return false
			}
			elems = append(elems, diffArrayElem{
				isStr:      true,
				val:        val,
				innerStart: innerStart,
				innerEnd:   innerEnd,
			})
			w.pos = next
		} else {
			elems = append(elems, diffArrayElem{isStr: false})
			if !w.walkValue(concatPath(path, "")) {
				return false
			}
		}
		w.skipWSAndComments(true)
		if w.pos >= len(w.src) {
			return false
		}
		if w.src[w.pos] == ',' {
			w.pos++
		} else if w.src[w.pos] != ']' {
			return false
		}
	}
	w.pos++
	redactDiffArrayElems(w.src, elems, path, w.agent, &w.edits)
	return true
}

func (w *tomlDiffWalker) skipBareScalar() bool {
	start := w.pos
	for w.pos < len(w.src) {
		c := w.src[w.pos]
		if c == ',' || c == ']' || c == '}' || c == '#' || c == '\r' || c == '\n' {
			break
		}
		if !isBareTOMLKeyByte(c) && c != '+' && c != '.' && c != ':' && c != ' ' && c != '\t' {
			return false
		}
		w.pos++
	}
	return strings.TrimSpace(w.src[start:w.pos]) != ""
}

// redactDiffSecretArgArrays scans plain-text arrays (single-line or multi-line)
// and reuses scanArgSliceForSecrets to redact both `--flag=literal` and
// separate `["--flag", "literal"]` argument elements.
func redactDiffSecretArgArrays(content string, isRef func(string) bool) string {
	var edits []diffStringEdit

	pos := 0
	for pos < len(content) {
		switch content[pos] {
		case '#':
			pos = skipToEndOfLine(content, pos)
		case '"', '\'':
			if _, _, _, next, ok := scanQuotedString(content, pos); ok {
				pos = next
			} else {
				pos++
			}
		case '[':
			pos = scanDiffArray(content, pos, isRef, &edits)
		default:
			pos++
		}
	}

	return applyDiffStringEdits(content, edits)
}

func applyDiffStringEdits(content string, edits []diffStringEdit) string {
	if len(edits) == 0 {
		return content
	}
	sort.Slice(edits, func(i, j int) bool {
		return edits[i].start < edits[j].start
	})
	var b strings.Builder
	last := 0
	for _, e := range edits {
		if e.start < last || e.start > e.end {
			continue
		}
		b.WriteString(content[last:e.start])
		b.WriteString(e.repl)
		last = e.end
	}
	b.WriteString(content[last:])
	return b.String()
}

func skipToEndOfLine(s string, pos int) int {
	for pos < len(s) && s[pos] != '\n' {
		pos++
	}
	return pos
}

func skipDiffWSAndComments(s string, pos int) int {
	for pos < len(s) {
		switch s[pos] {
		case ' ', '\t', '\r', '\n':
			pos++
		case '#':
			pos = skipToEndOfLine(s, pos)
		default:
			return pos
		}
	}
	return pos
}

// decodeBasicString decodes a quoted token the way the config parser does, so
// redaction sees the same value as the secret scanner.
func decodeBasicString(token string) (string, bool) {
	var dst struct {
		V string `toml:"v"`
	}
	if _, err := toml.Decode("v = "+token, &dst); err == nil {
		return dst.V, true
	}
	unq, err := strconv.Unquote(token)
	return unq, err == nil
}

// closingQuoteRun returns how many quotes at pos belong to the end of a TOML
// multi-line string: up to two content quotes may touch the closing three.
func closingQuoteRun(s string, pos int) int {
	run := 3
	for run < 5 && pos+run < len(s) && s[pos+run] == s[pos] {
		run++
	}
	return run
}

func scanQuotedString(s string, pos int) (val string, innerStart, innerEnd, next int, ok bool) {
	if pos >= len(s) {
		return "", 0, 0, pos, false
	}
	if strings.HasPrefix(s[pos:], `"""`) {
		innerStart = pos + 3
		for i := innerStart; i < len(s); {
			if s[i] == '\\' && i+1 < len(s) {
				i += 2
				continue
			}
			if strings.HasPrefix(s[i:], `"""`) {
				next = i + closingQuoteRun(s, i)
				innerEnd = next - 3
				if dec, ok := decodeBasicString(s[pos:next]); ok {
					return dec, innerStart, innerEnd, next, true
				}
				raw := strings.TrimPrefix(s[innerStart:innerEnd], "\r\n")
				raw = strings.TrimPrefix(raw, "\n")
				return raw, innerStart, innerEnd, next, true
			}
			i++
		}
		return "", 0, 0, pos, false
	}
	if strings.HasPrefix(s[pos:], `'''`) {
		innerStart = pos + 3
		endRel := strings.Index(s[innerStart:], `'''`)
		if endRel < 0 {
			return "", 0, 0, pos, false
		}
		next = innerStart + endRel + closingQuoteRun(s, innerStart+endRel)
		innerEnd = next - 3
		raw := strings.TrimPrefix(s[innerStart:innerEnd], "\r\n")
		raw = strings.TrimPrefix(raw, "\n")
		return raw, innerStart, innerEnd, next, true
	}
	if s[pos] == '"' {
		innerStart = pos + 1
		for i := innerStart; i < len(s) && s[i] != '\n'; {
			if s[i] == '\\' && i+1 < len(s) && s[i+1] != '\n' {
				i += 2
				continue
			}
			if s[i] == '"' {
				innerEnd = i
				val = s[innerStart:innerEnd]
				if strings.Contains(val, `\`) {
					if dec, ok := decodeBasicString(s[pos : i+1]); ok {
						val = dec
					}
				}
				return val, innerStart, innerEnd, i + 1, true
			}
			i++
		}
		return "", 0, 0, pos, false
	}
	if s[pos] == '\'' {
		innerStart = pos + 1
		for i := innerStart; i < len(s) && s[i] != '\n'; i++ {
			if s[i] == '\'' {
				innerEnd = i
				return s[innerStart:innerEnd], innerStart, innerEnd, i + 1, true
			}
		}
		return "", 0, 0, pos, false
	}
	return "", 0, 0, pos, false
}

func scanDiffArray(s string, openBracket int, isSafeRef func(string) bool, edits *[]diffStringEdit) int {
	pos := openBracket + 1
	var elems []diffArrayElem
	closed := false

	for pos < len(s) {
		pos = skipDiffWSAndComments(s, pos)
		if pos >= len(s) {
			break
		}
		if s[pos] == ']' {
			pos++
			closed = true
			break
		}
		if s[pos] == ',' {
			pos++
			continue
		}

		if s[pos] == '"' || s[pos] == '\'' {
			if val, innerStart, innerEnd, next, ok := scanQuotedString(s, pos); ok {
				afterStr := skipDiffWSAndComments(s, next)
				if afterStr < len(s) && (s[afterStr] == ',' || s[afterStr] == ']') {
					elems = append(elems, diffArrayElem{
						isStr:      true,
						val:        val,
						innerStart: innerStart,
						innerEnd:   innerEnd,
					})
					pos = afterStr
					if s[pos] == ',' {
						pos++
					}
					continue
				}
			}
		}

		elems = append(elems, diffArrayElem{isStr: false})
		braceDepth := 0
		for pos < len(s) {
			ch := s[pos]
			if ch == '#' {
				pos = skipToEndOfLine(s, pos)
				continue
			}
			if ch == '"' || ch == '\'' {
				if _, _, _, next, ok := scanQuotedString(s, pos); ok {
					pos = next
					continue
				}
				pos++
				continue
			}
			if ch == '[' {
				pos = scanDiffArray(s, pos, isSafeRef, edits)
				continue
			}
			if ch == '{' {
				braceDepth++
				pos++
				continue
			}
			if ch == '}' {
				if braceDepth > 0 {
					braceDepth--
				}
				pos++
				continue
			}
			if braceDepth == 0 && (ch == ',' || ch == ']') {
				if ch == ',' {
					pos++
				}
				break
			}
			pos++
		}
	}

	if !closed || len(elems) == 0 {
		return pos
	}

	redactSecretArgElems(s, elems, isSafeRef, edits)
	return pos
}

// redactStringText redacts secrets in the raw text of a JSON or TOML string
// whose decoded value is val. Raw text that ends with the value as written
// keeps everything but the secret; otherwise escapes shift positions, so the
// whole text is replaced. queryRef matches the references that are safe as a
// whole URL query value, textRef those that are safe anywhere else.
func redactStringText(raw, val string, textRef, queryRef func(string) bool) string {
	redacted := redactStringTextLines(redactURLQuery(val, queryRef), textRef)
	if redacted == val && !stringTextHasSecret(val, textRef, queryRef) {
		return raw
	}
	if lead, ok := strings.CutSuffix(raw, val); ok && !stringTextHasSecret(redacted, textRef, queryRef) {
		return lead + redacted
	}
	return "***"
}

// stringTextHasSecret applies the scanner's own value and URL checks.
func stringTextHasSecret(text string, textRef, queryRef func(string) bool) bool {
	if looksLikeSecretValue(text, refOrRedacted(textRef)) {
		return true
	}
	cleaned := strings.ReplaceAll(text, "://***@", "://")
	return len(scanURLForSecretWarnings("", "", "", cleaned, "", refOrRedacted(queryRef))) > 0
}

// redactURLQuery redacts the query values that scanURLForSecretWarnings flags,
// judging decoded names and values before any other edit can change a name.
func redactURLQuery(text string, isRef func(string) bool) string {
	if _, err := url.Parse(text); err != nil {
		return text
	}
	base, fragment, hasFragment := strings.Cut(text, "#")
	base, query, hasQuery := strings.Cut(base, "?")
	if !hasQuery {
		return text
	}
	pairs := strings.Split(query, "&")
	for i, pair := range pairs {
		name, val, _ := strings.Cut(pair, "=")
		if isScannedKVSecret(queryUnescape(name), queryUnescape(val), false, refOrRedacted(isRef)) {
			pairs[i] = name + "=***"
		}
	}
	text = base + "?" + strings.Join(pairs, "&")
	if hasFragment {
		text += "#" + fragment
	}
	return text
}

func queryUnescape(s string) string {
	if dec, err := url.QueryUnescape(s); err == nil {
		return dec
	}
	return s
}

// redactStringTextLines is redactDiffLines plus `Cookie: value` style headers.
func redactStringTextLines(text string, isRef func(string) bool) string {
	isSafe := refOrRedacted(isRef)
	lines := splitLinesPreserve(redactDiffLines(text, isRef))
	for i, line := range lines {
		eol := lineEnding(line)
		lines[i] = replaceSubmatchIndexes(strings.TrimSuffix(line, eol), diffHeaderLineRe, func(src string, idx []int) (int, int, string, bool) {
			name, val := src[idx[2]:idx[3]], src[idx[4]:idx[5]]
			if !isSecretKey(name) || isSafeTextValue(strings.TrimSpace(val), strings.EqualFold(name, "Authorization"), isSafe) {
				return 0, 0, "", false
			}
			return idx[4], idx[5], "***", true
		}) + eol
	}
	return strings.Join(lines, "")
}

func refOrRedacted(isRef func(string) bool) func(string) bool {
	return func(s string) bool { return s == "***" || (isRef != nil && isRef(s)) }
}

// isSafeTextValue is isSafeNativeValue for text the scanner does not judge by
// key, where any capitalization of "Bearer" is fine.
func isSafeTextValue(val string, allowBearer bool, isRef func(string) bool) bool {
	const bearer = "Bearer "
	if allowBearer && len(val) > len(bearer) && strings.EqualFold(val[:len(bearer)], bearer) {
		val = val[len(bearer):]
	}
	return isRef(val)
}

func redactDiffLine(line string, isRef func(string) bool) string {
	eol := lineEnding(line)
	body := strings.TrimSuffix(line, eol)
	isSafe := refOrRedacted(isRef)

	// 1. JSON "key": "value"
	body = replaceSubmatchIndexes(body, diffJSONKVRe, func(src string, idx []int) (int, int, string, bool) {
		key := src[idx[2]:idx[3]]
		val := src[idx[6]:idx[7]]
		if val == "" || !isSecretKey(key) || isSafeTextValue(val, strings.EqualFold(key, "Authorization"), isSafe) {
			return 0, 0, "", false
		}
		return idx[6], idx[7], "***", true
	})

	// 2. TOML key = "value" or key = 'value' (including inside inline tables)
	body = replaceSubmatchIndexes(body, diffTOMLKVRe, func(src string, idx []int) (int, int, string, bool) {
		key := firstMatchedGroup(src, idx, 1, 2, 3)
		valStart, valEnd := firstMatchedSpan(idx, 5, 6)
		if valStart < 0 {
			return 0, 0, "", false
		}
		val := src[valStart:valEnd]
		if val == "" || !isSecretKey(key) || isSafeTextValue(val, strings.EqualFold(key, "Authorization"), isSafe) {
			return 0, 0, "", false
		}
		return valStart, valEnd, "***", true
	})

	// 3. URL embedded credentials and secret query parameters.
	body = diffURLUserinfoRe.ReplaceAllString(body, "${1}***${3}")
	body = replaceSubmatchIndexes(body, diffURLQueryParamRe, func(src string, idx []int) (int, int, string, bool) {
		key := src[idx[4]:idx[5]]
		val := src[idx[6]:idx[7]]
		if !isSecretKey(queryUnescape(key)) || isSafe(queryUnescape(val)) {
			return 0, 0, "", false
		}
		return idx[6], idx[7], "***", true
	})

	// 4. Secret CLI flags --flag=value.
	body = replaceSubmatchIndexes(body, diffSecretArgFlagEqRe, func(src string, idx []int) (int, int, string, bool) {
		val := src[idx[4]:idx[5]]
		if val == "" || isSafe(val) {
			return 0, 0, "", false
		}
		return idx[4], idx[5], "***", true
	})

	// 5. Bearer <literal> tokens.
	body = replaceSubmatchIndexes(body, diffBearerTokenRe, func(src string, idx []int) (int, int, string, bool) {
		tok := src[idx[2]:idx[3]]
		if tok == "" || isSafe(tok) {
			return 0, 0, "", false
		}
		return idx[2], idx[3], "***", true
	})

	// 6. Known token-shape regexes (reusing secretValueRes).
	for _, re := range secretValueRes {
		body = replaceSubmatchIndexes(body, re, func(_ string, idx []int) (int, int, string, bool) {
			if len(idx) < 4 || idx[2] < 0 {
				return 0, 0, "", false
			}
			return idx[2], idx[3], "***", true
		})
	}

	return body + eol
}

func replaceSubmatchIndexes(s string, re *regexp.Regexp, fn func(src string, idx []int) (start, end int, repl string, ok bool)) string {
	matches := re.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	changed := false
	for _, idx := range matches {
		start, end, repl, ok := fn(s, idx)
		if !ok || start < last {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(repl)
		last = end
		changed = true
	}
	if !changed {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func firstMatchedGroup(s string, idx []int, groups ...int) string {
	start, end := firstMatchedSpan(idx, groups...)
	if start < 0 {
		return ""
	}
	return s[start:end]
}

func firstMatchedSpan(idx []int, groups ...int) (int, int) {
	for _, g := range groups {
		if 2*g+1 < len(idx) && idx[2*g] >= 0 {
			return idx[2*g], idx[2*g+1]
		}
	}
	return -1, -1
}

func renderRefValue(val string, formatVar func(name string) string) string {
	if name, ok := parseEnvRef(val); ok {
		return formatVar(name)
	}
	if name, ok := parseBearerEnvRef(val); ok {
		return "Bearer " + formatVar(name)
	}
	return val
}

func renderDollarBraceVar(name string) string { return "${" + name + "}" }
func renderOpenCodeVar(name string) string    { return "{env:" + name + "}" }

// --- Claude Code MCP ---

func resolveClaudeMCPPath(home string, getenv func(string) string) string {
	if dir := strings.TrimSpace(getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		return filepath.Join(filepath.Clean(dir), ".claude.json")
	}
	return filepath.Join(home, ".claude.json")
}

func renderClaudeMCPServerObject(srv MCPServerSpec) *jsonObject {
	obj := &jsonObject{}
	switch srv.Transport {
	case MCPTransportStdio:
		obj.Set("type", newJSONString("stdio"))
		obj.Set("command", newJSONString(srv.Command))
		args := srv.Args
		if args == nil {
			args = []string{}
		}
		obj.SetStringArray("args", args)
		if len(srv.Env) > 0 {
			envObj := &jsonObject{}
			for _, k := range sortedMapKeys(srv.Env) {
				envObj.Set(k, newJSONString(renderRefValue(srv.Env[k], renderDollarBraceVar)))
			}
			obj.Set("env", envObj)
		}
	case MCPTransportHTTP:
		obj.Set("type", newJSONString("http"))
		obj.Set("url", newJSONString(srv.URL))
		if len(srv.Headers) > 0 {
			hdrObj := &jsonObject{}
			for _, k := range sortedMapKeys(srv.Headers) {
				hdrObj.Set(k, newJSONString(renderRefValue(srv.Headers[k], renderDollarBraceVar)))
			}
			obj.Set("headers", hdrObj)
		}
	}
	return obj
}

func marshalCompactJSON(obj *jsonObject) (string, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(obj.MarshalIndent())); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// claudeServerSemanticEqual compares an existing Claude mcpServers entry with a
// DevEx-rendered entry, treating omitted default fields (type:"stdio" when
// command is set, empty args/env/headers) as equivalent.
func claudeServerSemanticEqual(existing jsonValue, desired *jsonObject) bool {
	exObj, ok := existing.(*jsonObject)
	if !ok {
		return false
	}
	return jsonSemanticEqual(normalizeClaudeServerObj(exObj), normalizeClaudeServerObj(desired))
}

func normalizeClaudeServerObj(in *jsonObject) *jsonObject {
	out := in.Clone()
	if _, hasType := out.Get("type"); !hasType {
		if _, hasCmd := out.Get("command"); hasCmd {
			out.Set("type", newJSONString("stdio"))
		}
	}
	if v, ok := out.Get("args"); ok {
		if arr, isArr := v.(*jsonArray); isArr && len(arr.Items) == 0 {
			out.Delete("args")
		}
	}
	for _, mapKey := range []string{"env", "headers"} {
		if v, ok := out.Get(mapKey); ok {
			if sub, isObj := v.(*jsonObject); isObj && len(sub.Entries) == 0 {
				out.Delete(mapKey)
			}
		}
	}
	return out
}

func hashClaudeServerValue(val jsonValue) string {
	if val == nil {
		return ""
	}
	if obj, ok := val.(*jsonObject); ok {
		return canonicalJSONSHA256(normalizeClaudeServerObj(obj))
	}
	return canonicalJSONSHA256(val)
}

func planClaudeMCP(
	servers []MCPServerSpec,
	home string,
	env Env,
	prev AgentManagedState,
) (diffPlan *MCPDiffPlan, actions []MCPCommandAction, notice string, startOwned, ownedMCP []string, resolvedPath string, skipped bool, unclearMsg string, warnings []string, err error) {
	claudeJSONPath := resolveClaudeMCPPath(home, env.Getenv)
	resolvedPath, err = resolveCanonicalWriteTarget(claudeJSONPath)
	if err != nil {
		return nil, nil, "", nil, nil, "", false, "", nil, err
	}
	committedMCP := prevMCPServersForPath(prev, resolvedPath)
	pendingMap := prev.PendingClaudeMCP[filepath.Clean(resolvedPath)]

	noMCPWork := len(servers) == 0 && len(committedMCP) == 0 && len(pendingMap) == 0
	beforeRaw, exists, mode, readErr := readExistingFile(claudeJSONPath, settingsFileMode)
	if readErr != nil {
		if noMCPWork {
			return nil, nil, "", nil, nil, resolvedPath, false, "", nil, nil
		}
		return nil, nil, "", nil, nil, resolvedPath, false, "", nil, readErr
	}

	var existingMCP *jsonObject
	var dupKeys []string
	if exists && strings.TrimSpace(beforeRaw) != "" {
		doc, parseErr := ParseJSONObject([]byte(beforeRaw), claudeJSONPath)
		if parseErr != nil {
			if noMCPWork {
				return nil, nil, "", nil, nil, resolvedPath, false, "", nil, nil
			}
			return nil, nil, "", nil, nil, resolvedPath, false, "", nil, parseErr
		}
		dupKeys = doc.DuplicateKeys
		if !noMCPWork {
			if err := hiddenSectionError(claudeJSONPath, dupKeys, "/mcpServers"); err != nil {
				return nil, nil, "", nil, nil, resolvedPath, false, "", nil, err
			}
		}
		if rawMCP, ok := doc.Get("mcpServers"); ok {
			obj, isObj := rawMCP.(*jsonObject)
			if !isObj {
				if noMCPWork {
					return nil, nil, "", nil, nil, resolvedPath, false, "", nil, nil
				}
				return nil, nil, "", nil, nil, resolvedPath, false, "", nil, fmt.Errorf("%s: key \"mcpServers\" must be a JSON object", claudeJSONPath)
			}
			existingMCP = obj
		}
	}

	warnings = scanJSONMCPServers(AgentClaude, claudeJSONPath, existingMCP, nativeRefMatcher(AgentClaude))

	if noMCPWork {
		return nil, nil, "", nil, nil, resolvedPath, false, "", warnings, nil
	}

	claudeBin, lookErr := env.LookPath("claude")
	if lookErr != nil {
		notice = "skipped (claude binary not found on PATH; install Claude Code and re-run 'devex agent apply' to manage Claude MCP servers): claude mcp"
		return nil, nil, notice, nil, nil, resolvedPath, true, "", warnings, nil //nolint:nilerr // the notice tells the user
	}

	if existingMCP == nil {
		existingMCP = &jsonObject{}
	}
	beforeMCP := existingMCP.Clone()
	afterMCP := existingMCP.Clone()

	// Reconcile committed ownership with any per-server pending records.
	var certainOwned []string
	var unclearServers []string
	for _, name := range committedMCP {
		if _, hasPend := pendingMap[name]; hasPend {
			continue
		}
		if _, present := beforeMCP.Get(name); present {
			certainOwned = append(certainOwned, name)
		}
	}
	pendingNames := make([]string, 0, len(pendingMap))
	for name := range pendingMap {
		pendingNames = append(pendingNames, name)
	}
	sort.Strings(pendingNames)
	for _, name := range pendingNames {
		pend := pendingMap[name]
		val, present := beforeMCP.Get(name)
		if !present {
			continue // absent -> not DevEx's
		}
		curHash := hashClaudeServerValue(val)
		switch curHash {
		case pend.AfterHash:
			if pend.AfterOwned {
				certainOwned = append(certainOwned, name)
			}
		case pend.BeforeHash:
			if slices.Contains(committedMCP, name) {
				certainOwned = append(certainOwned, name)
			}
		default:
			unclearServers = append(unclearServers, name)
		}
	}
	certainOwned = uniqueStrings(certainOwned)

	desiredByName := make(map[string]MCPServerSpec, len(servers))
	desiredOrder := make([]string, 0, len(servers))
	for _, srv := range servers {
		desiredByName[srv.Name] = srv
		desiredOrder = append(desiredOrder, srv.Name)
	}

	// Check unclear servers against desired: identical -> adopt, different -> conflict error,
	// not desired -> leave the MCP section alone and report unclear.
	var remainingUnclear []string
	for _, name := range unclearServers {
		srv, wanted := desiredByName[name]
		if !wanted {
			remainingUnclear = append(remainingUnclear, name)
			continue
		}
		desiredObj := renderClaudeMCPServerObject(srv)
		existingVal, _ := beforeMCP.Get(name)
		if !claudeServerSemanticEqual(existingVal, desiredObj) {
			return nil, nil, "", nil, nil, resolvedPath, false, "", warnings, fmt.Errorf("MCP server %q already exists in %s and is not managed by DevEx (remove it or match its configuration)", name, claudeJSONPath)
		}
		// Identical: will be adopted below.
	}

	if len(remainingUnclear) > 0 {
		entries := make([]string, 0, len(remainingUnclear))
		for _, name := range remainingUnclear {
			entries = append(entries, fmt.Sprintf("mcp server %q", name))
		}
		unclearMsg = formatUnclearMessage(AgentClaude, claudeJSONPath+" (mcpServers)", entries)
		diffPlan = &MCPDiffPlan{
			Agent:  AgentClaude,
			Path:   claudeJSONPath,
			Action: actionUnchanged,
			Before: beforeMCP.MarshalIndent(),
			After:  beforeMCP.MarshalIndent(),
			Exists: exists,
			Mode:   uint32(mode),
		}
		return diffPlan, nil, "", certainOwned, certainOwned, resolvedPath, false, unclearMsg, warnings, nil
	}

	// 1. Plan removals for previously managed servers no longer declared.
	for _, prevName := range certainOwned {
		if _, stillWanted := desiredByName[prevName]; stillWanted {
			continue
		}
		if existingVal, present := afterMCP.Get(prevName); present {
			afterMCP.Delete(prevName)
			actions = append(actions, MCPCommandAction{
				ServerName: prevName,
				Kind:       "remove",
				Binary:     claudeBin,
				Args:       []string{"mcp", "remove", "--scope", "user", prevName},
				BeforeHash: hashClaudeServerValue(existingVal),
				AfterHash:  "",
			})
		}
	}

	// 2. Plan additions and updates for desired servers.
	var adopted []string
	for _, name := range desiredOrder {
		srv := desiredByName[name]
		desiredObj := renderClaudeMCPServerObject(srv)
		desiredHash := hashClaudeServerValue(desiredObj)
		existingVal, present := beforeMCP.Get(name)
		wasManaged := slices.Contains(certainOwned, name)

		if present {
			if claudeServerSemanticEqual(existingVal, desiredObj) {
				// Semantically identical: adopt if unmanaged, no command needed.
				if !wasManaged {
					adopted = append(adopted, name)
				}
				continue
			}
			if !wasManaged {
				return nil, nil, "", nil, nil, resolvedPath, false, "", warnings, fmt.Errorf("MCP server %q already exists in %s and is not managed by DevEx (remove it or match its configuration)", name, claudeJSONPath)
			}
			afterMCP.Set(name, desiredObj)
			compact, compactErr := marshalCompactJSON(desiredObj)
			if compactErr != nil {
				return nil, nil, "", nil, nil, resolvedPath, false, "", warnings, fmt.Errorf("encode Claude MCP server %q: %w", name, compactErr)
			}
			actions = append(actions,
				MCPCommandAction{
					ServerName: name,
					Kind:       "remove",
					Binary:     claudeBin,
					Args:       []string{"mcp", "remove", "--scope", "user", name},
					BeforeHash: hashClaudeServerValue(existingVal),
					AfterHash:  "",
				},
				MCPCommandAction{
					ServerName: name,
					Kind:       "add",
					Binary:     claudeBin,
					Args:       []string{"mcp", "add-json", "--scope", "user", name, compact},
					BeforeHash: "",
					AfterHash:  desiredHash,
				},
			)
			continue
		}

		afterMCP.Set(name, desiredObj)
		compact, compactErr := marshalCompactJSON(desiredObj)
		if compactErr != nil {
			return nil, nil, "", nil, nil, resolvedPath, false, "", warnings, fmt.Errorf("encode Claude MCP server %q: %w", name, compactErr)
		}
		actions = append(actions, MCPCommandAction{
			ServerName: name,
			Kind:       "add",
			Binary:     claudeBin,
			Args:       []string{"mcp", "add-json", "--scope", "user", name, compact},
			BeforeHash: "",
			AfterHash:  desiredHash,
		})
	}

	// Compute startOwned and ownedMCP using the exact same transition order as
	// applyAgentMCP so cur.equal(next) holds immediately after the last command.
	startOwned = uniqueStrings(append(slices.Clone(certainOwned), adopted...))
	ownedMCP = slices.Clone(startOwned)
	for _, act := range actions {
		switch act.Kind {
		case "add":
			ownedMCP = uniqueStrings(append(ownedMCP, act.ServerName))
		case "remove":
			ownedMCP = slices.DeleteFunc(ownedMCP, func(n string) bool { return n == act.ServerName })
		}
	}

	action := actionUnchanged
	if len(actions) > 0 {
		for _, dup := range dupKeys {
			if isPathAtOrBelow(dup, "/mcpServers") {
				return nil, nil, "", nil, nil, resolvedPath, false, "", warnings, duplicateKeyError(claudeJSONPath, dup)
			}
		}
		if exists {
			action = actionUpdate
		} else {
			action = actionCreate
		}
	}
	diffPlan = &MCPDiffPlan{
		Agent:  AgentClaude,
		Path:   claudeJSONPath,
		Action: action,
		Before: beforeMCP.MarshalIndent(),
		After:  afterMCP.MarshalIndent(),
		Exists: exists,
		Mode:   uint32(mode),
	}
	return diffPlan, actions, "", startOwned, ownedMCP, resolvedPath, false, "", warnings, nil
}

// --- Codex MCP ---

// CodexMCPTable holds the structured Codex [mcp_servers.<name>] configuration.
type CodexMCPTable struct {
	Command           string
	Args              []string
	EnvVars           []string
	Env               map[string]string
	URL               string
	BearerTokenEnvVar string
	EnvHTTPHeaders    map[string]string
	HTTPHeaders       map[string]string
}

func buildCodexMCPTable(srv MCPServerSpec) (CodexMCPTable, error) {
	var tbl CodexMCPTable
	switch srv.Transport {
	case MCPTransportStdio:
		tbl.Command = srv.Command
		tbl.Args = slices.Clone(srv.Args)
		for _, k := range sortedMapKeys(srv.Env) {
			v := srv.Env[k]
			if refVar, isRef := parseEnvRef(v); isRef {
				if refVar != k {
					return CodexMCPTable{}, fmt.Errorf("MCP server %q env.%s references ${env:%s}, which cannot be expressed safely in Codex (Codex env_vars only forwards an environment variable under its own name)", srv.Name, k, refVar)
				}
				tbl.EnvVars = append(tbl.EnvVars, refVar)
				continue
			}
			if tbl.Env == nil {
				tbl.Env = map[string]string{}
			}
			tbl.Env[k] = v
		}
	case MCPTransportHTTP:
		tbl.URL = srv.URL
		for _, k := range sortedMapKeys(srv.Headers) {
			v := srv.Headers[k]
			if strings.EqualFold(k, "Authorization") {
				if refVar, isBearer := parseBearerEnvRef(v); isBearer {
					tbl.BearerTokenEnvVar = refVar
					continue
				}
			}
			if refVar, isRef := parseEnvRef(v); isRef {
				if tbl.EnvHTTPHeaders == nil {
					tbl.EnvHTTPHeaders = map[string]string{}
				}
				tbl.EnvHTTPHeaders[k] = refVar
				continue
			}
			if tbl.HTTPHeaders == nil {
				tbl.HTTPHeaders = map[string]string{}
			}
			tbl.HTTPHeaders[k] = v
		}
	default:
		return CodexMCPTable{}, fmt.Errorf("MCP server %q: unsupported transport %q", srv.Name, srv.Transport)
	}
	return tbl, nil
}

// --- Gemini CLI MCP ---

func renderGeminiMCPServerObject(srv MCPServerSpec) *jsonObject {
	obj := &jsonObject{}
	switch srv.Transport {
	case MCPTransportStdio:
		obj.Set("command", newJSONString(srv.Command))
		if len(srv.Args) > 0 {
			obj.SetStringArray("args", srv.Args)
		}
		if len(srv.Env) > 0 {
			envObj := &jsonObject{}
			for _, k := range sortedMapKeys(srv.Env) {
				envObj.Set(k, newJSONString(renderRefValue(srv.Env[k], renderDollarBraceVar)))
			}
			obj.Set("env", envObj)
		}
	case MCPTransportHTTP:
		obj.Set("httpUrl", newJSONString(srv.URL))
		if len(srv.Headers) > 0 {
			hdrObj := &jsonObject{}
			for _, k := range sortedMapKeys(srv.Headers) {
				hdrObj.Set(k, newJSONString(renderRefValue(srv.Headers[k], renderDollarBraceVar)))
			}
			obj.Set("headers", hdrObj)
		}
	}
	return obj
}

// --- OpenCode MCP ---

func renderOpenCodeMCPServerObject(srv MCPServerSpec) *jsonObject {
	return renderOpenCodeMCPServerObjectWithMode(srv, false)
}

func renderOpenCodeV2MCPServerObject(srv MCPServerSpec) *jsonObject {
	return renderOpenCodeMCPServerObjectWithMode(srv, true)
}

func renderOpenCodeMCPServerObjectWithMode(srv MCPServerSpec, v2 bool) *jsonObject {
	obj := &jsonObject{}
	switch srv.Transport {
	case MCPTransportStdio:
		obj.Set("type", newJSONString("local"))
		cmdSlice := make([]string, 0, 1+len(srv.Args))
		cmdSlice = append(cmdSlice, srv.Command)
		cmdSlice = append(cmdSlice, srv.Args...)
		obj.SetStringArray("command", cmdSlice)
		if len(srv.Env) > 0 {
			envObj := &jsonObject{}
			for _, k := range sortedMapKeys(srv.Env) {
				envObj.Set(k, newJSONString(renderRefValue(srv.Env[k], renderOpenCodeVar)))
			}
			obj.Set("environment", envObj)
		}
		if v2 {
			obj.Set("disabled", newJSONBool(false))
		} else {
			obj.Set("enabled", newJSONBool(true))
		}
	case MCPTransportHTTP:
		obj.Set("type", newJSONString("remote"))
		obj.Set("url", newJSONString(srv.URL))
		if len(srv.Headers) > 0 {
			hdrObj := &jsonObject{}
			for _, k := range sortedMapKeys(srv.Headers) {
				hdrObj.Set(k, newJSONString(renderRefValue(srv.Headers[k], renderOpenCodeVar)))
			}
			obj.Set("headers", hdrObj)
		}
		if v2 {
			obj.Set("disabled", newJSONBool(false))
		} else {
			obj.Set("enabled", newJSONBool(true))
		}
	}
	return obj
}

// mergeOpenCodeMCPServers reconciles DevEx-managed MCP servers for OpenCode,
// supporting both the legacy `mcp.<name>` shape (with `enabled: true`) and the
// OpenCode v2 `mcp.servers.<name>` shape (with `disabled: false`). When both
// opencode.json and opencode.jsonc exist, entries DevEx owns in the non-target
// file are ignored (they are being moved), identical unmanaged servers in the
// non-target file are accepted in place without duplicating them into the
// target, and conflicting unmanaged servers return an error.
func mergeOpenCodeMCPServers(
	settingsPath, otherPath string,
	ownedInOtherMCP []string,
	doc *jsonObject,
	servers []MCPServerSpec,
	prevManaged []string,
	prevContainerCreated bool,
) (owned []string, containerCreated bool, warnings []string, err error) {
	var acceptedInOther map[string]bool
	if otherPath != "" && len(servers) > 0 {
		acceptedInOther, err = checkOpenCodeNonTargetConflicts(settingsPath, otherPath, ownedInOtherMCP, servers)
		if err != nil {
			return nil, false, nil, err
		}
	}

	var mcpObj *jsonObject
	if raw, ok := doc.Get("mcp"); ok {
		obj, isObj := raw.(*jsonObject)
		if !isObj {
			if len(servers) == 0 && len(prevManaged) == 0 {
				return nil, false, nil, nil
			}
			return nil, false, nil, fmt.Errorf("%s: key %q must be a JSON object", settingsPath, "mcp")
		}
		mcpObj = obj
	}

	v2Servers, isV2 := openCodeV2ServersContainer(mcpObj)

	// If an identical unmanaged server exists in the non-target file and the
	// target does not already have it, leave it where the user put it.
	effectiveServers := servers
	if len(acceptedInOther) > 0 {
		effectiveServers = make([]MCPServerSpec, 0, len(servers))
		for _, srv := range servers {
			if acceptedInOther[srv.Name] {
				var targetContainer *jsonObject
				if isV2 {
					targetContainer = v2Servers
				} else {
					targetContainer = mcpObj
				}
				if targetContainer == nil {
					continue
				}
				if _, inTarget := targetContainer.Get(srv.Name); !inTarget {
					continue
				}
			}
			effectiveServers = append(effectiveServers, srv)
		}
	}

	// OpenCode v2 layout: DevEx never creates `mcp.servers`, so never remove it.
	if isV2 {
		owned, warnings, err = mergeJSONMCPServerContainer(
			AgentOpenCode,
			settingsPath,
			v2Servers,
			effectiveServers,
			prevManaged,
			renderOpenCodeV2MCPServerObject,
			nativeRefMatcher(AgentOpenCode),
		)
		if err != nil {
			return nil, false, warnings, err
		}
		return owned, false, warnings, nil
	}

	return mergeJSONMCPServers(
		AgentOpenCode,
		settingsPath,
		"mcp",
		doc,
		effectiveServers,
		prevManaged,
		prevContainerCreated,
		renderOpenCodeMCPServerObject,
		nativeRefMatcher(AgentOpenCode),
	)
}

func openCodeV2ServersContainer(mcpObj *jsonObject) (*jsonObject, bool) {
	if mcpObj == nil {
		return nil, false
	}
	rawServers, hasServers := mcpObj.Get("servers")
	if !hasServers {
		return nil, false
	}
	serversObj, isObj := rawServers.(*jsonObject)
	if !isObj {
		return nil, false
	}
	// A v2 container maps names to server objects; a legacy server named
	// "servers" has scalar or array fields such as type and command.
	for _, entry := range serversObj.Entries {
		if _, isServer := entry.Value.(*jsonObject); !isServer {
			return nil, false
		}
	}
	return serversObj, true
}

func checkOpenCodeNonTargetConflicts(settingsPath, otherPath string, ownedInOtherMCP []string, servers []MCPServerSpec) (map[string]bool, error) {
	rawContent, exists, _, err := readExistingFile(otherPath, settingsFileMode)
	if err != nil {
		return nil, err
	}
	if !exists || strings.TrimSpace(rawContent) == "" {
		return nil, nil
	}
	otherDoc, err := ParseJSONObject([]byte(rawContent), otherPath)
	if err != nil {
		return nil, err
	}
	rawMCP, ok := otherDoc.Get("mcp")
	if !ok {
		return nil, nil
	}
	mcpObj, isObj := rawMCP.(*jsonObject)
	if !isObj {
		return nil, nil
	}

	v2Servers, isV2 := openCodeV2ServersContainer(mcpObj)
	container := mcpObj
	renderFn := renderOpenCodeMCPServerObject
	if isV2 {
		container = v2Servers
		renderFn = renderOpenCodeV2MCPServerObject
	}

	var accepted map[string]bool
	for _, srv := range servers {
		existingVal, present := container.Get(srv.Name)
		if !present {
			continue
		}
		if slices.Contains(ownedInOtherMCP, srv.Name) {
			continue
		}
		if jsonSemanticEqual(existingVal, renderFn(srv)) {
			if accepted == nil {
				accepted = make(map[string]bool)
			}
			accepted[srv.Name] = true
			continue
		}
		return nil, fmt.Errorf("MCP server %q already exists in %s (non-target OpenCode config) and is not managed by DevEx; remove it there so DevEx can manage it in %s", srv.Name, otherPath, settingsPath)
	}
	return accepted, nil
}

// mergeJSONMCPServers reconciles DevEx-managed MCP server entries inside a JSON
// object key (e.g. "mcpServers" for Gemini or "mcp" for OpenCode) while
// preserving unmanaged entries, checking conflicts, adopting identical entries,
// and scanning existing entries for literal secrets. An empty container key is
// removed only when DevEx created it.
func mergeJSONMCPServers(
	agent, settingsPath, rootKey string,
	doc *jsonObject,
	servers []MCPServerSpec,
	prevManaged []string,
	prevContainerCreated bool,
	renderServer func(MCPServerSpec) *jsonObject,
	isNativeRef func(string) bool,
) (owned []string, containerCreated bool, warnings []string, err error) {
	var existingMap *jsonObject
	existedBefore := false
	if raw, ok := doc.Get(rootKey); ok {
		existedBefore = true
		obj, isObj := raw.(*jsonObject)
		if !isObj {
			if len(servers) == 0 && len(prevManaged) == 0 {
				return nil, false, nil, nil
			}
			return nil, false, nil, fmt.Errorf("%s: key %q must be a JSON object", settingsPath, rootKey)
		}
		existingMap = obj
	}

	containerCreated = prevContainerCreated
	if !existedBefore && len(servers) > 0 {
		existingMap, err = doc.EnsureObject(rootKey)
		if err != nil {
			return nil, false, nil, fmt.Errorf("%s: %w", settingsPath, err)
		}
		containerCreated = true
	}

	owned, warnings, err = mergeJSONMCPServerContainer(agent, settingsPath, existingMap, servers, prevManaged, renderServer, isNativeRef)
	if err != nil {
		return nil, false, warnings, err
	}

	if len(owned) == 0 {
		if existingMap != nil && len(existingMap.Entries) == 0 && len(servers) == 0 && len(prevManaged) > 0 && containerCreated {
			doc.Delete(rootKey)
		}
		containerCreated = false
	}

	return owned, containerCreated, warnings, nil
}

func mergeJSONMCPServerContainer(
	agent, settingsPath string,
	existingMap *jsonObject,
	servers []MCPServerSpec,
	prevManaged []string,
	renderServer func(MCPServerSpec) *jsonObject,
	isNativeRef func(string) bool,
) (owned []string, warnings []string, err error) {
	if existingMap != nil {
		warnings = scanJSONMCPServers(agent, settingsPath, existingMap, isNativeRef)
	}

	if len(servers) == 0 && len(prevManaged) == 0 {
		return nil, warnings, nil
	}

	desiredByName := make(map[string]MCPServerSpec, len(servers))
	desiredOrder := make([]string, 0, len(servers))
	for _, srv := range servers {
		desiredByName[srv.Name] = srv
		desiredOrder = append(desiredOrder, srv.Name)
	}

	if existingMap != nil {
		for _, prevName := range prevManaged {
			if _, want := desiredByName[prevName]; !want {
				existingMap.Delete(prevName)
			}
		}
	}

	owned = make([]string, 0, len(desiredOrder))
	for _, name := range desiredOrder {
		desiredObj := renderServer(desiredByName[name])
		existingVal, present := existingMap.Get(name)
		wasManaged := slices.Contains(prevManaged, name)

		if present {
			if jsonSemanticEqual(existingVal, desiredObj) {
				owned = append(owned, name)
				continue
			}
			if !wasManaged {
				return nil, warnings, fmt.Errorf("MCP server %q already exists in %s and is not managed by DevEx (remove it or match its configuration)", name, settingsPath)
			}
		}
		existingMap.Set(name, desiredObj)
		owned = append(owned, name)
	}

	return owned, warnings, nil
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedQueryKeys(q url.Values) []string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
