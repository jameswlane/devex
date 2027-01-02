package trybox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// requiredCapabilities is the minimal capability set needed for package
// managers, sudo, service package installation, and file capabilities.
var requiredCapabilities = []string{
	"CHOWN",
	"DAC_OVERRIDE",
	"FOWNER",
	"FSETID",
	"SETGID",
	"SETUID",
	"SETFCAP",
	"KILL",
	"SYS_CHROOT",
	"AUDIT_WRITE",
}

// allowedCapMask is the exact Linux capability bitmask for requiredCapabilities:
// CHOWN(0), DAC_OVERRIDE(1), FOWNER(3), FSETID(4), KILL(5), SETGID(6),
// SETUID(7), SYS_CHROOT(18), AUDIT_WRITE(29), SETFCAP(31).
const allowedCapMask uint64 = (1 << 0) |
	(1 << 1) |
	(1 << 3) |
	(1 << 4) |
	(1 << 5) |
	(1 << 6) |
	(1 << 7) |
	(1 << 18) |
	(1 << 29) |
	(1 << 31)

var baseAllowedEnvNames = map[string]struct{}{
	"PATH":      {},
	"HOME":      {},
	"HOSTNAME":  {},
	"TERM":      {},
	"container": {},
	"PWD":       {},
}

// shellBookkeepingEnvNames are added by /bin/sh (when backed by bash) inside
// the exec probe process itself, not inherited from the host or engine.
var shellBookkeepingEnvNames = map[string]struct{}{
	"SHLVL": {},
	"_":     {},
}

type imageInspect struct {
	Size         int64  `json:"Size"`
	Architecture string `json:"Architecture"`
	Config       struct {
		Env     []string       `json:"Env"`
		Volumes map[string]any `json:"Volumes"`
	} `json:"Config"`
}

type imageMeta struct {
	size     int64
	envNames map[string]struct{}
	volumes  map[string]struct{}
}

type containerInspect struct {
	ID     string         `json:"Id"`
	Mounts []mountInspect `json:"Mounts"`
	Config struct {
		Env    []string          `json:"Env"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		Privileged        bool             `json:"Privileged"`
		Binds             []string         `json:"Binds"`
		Devices           []deviceInspect  `json:"Devices"`
		DeviceCgroupRules []string         `json:"DeviceCgroupRules"`
		DeviceRequests    []any            `json:"DeviceRequests"`
		NetworkMode       string           `json:"NetworkMode"`
		PidMode           string           `json:"PidMode"`
		IpcMode           string           `json:"IpcMode"`
		UTSMode           string           `json:"UTSMode"`
		PublishAllPorts   bool             `json:"PublishAllPorts"`
		PortBindings      map[string][]any `json:"PortBindings"`
		CapAdd            []string         `json:"CapAdd"`
		SecurityOpt       []string         `json:"SecurityOpt"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string][]any `json:"Ports"`
	} `json:"NetworkSettings"`
}

type mountInspect struct {
	Type        string `json:"Type"`
	Destination string `json:"Destination"`
}

type deviceInspect struct {
	PathInContainer string `json:"PathInContainer"`
}

// inspectImage returns false when there is no such image for this computer's
// architecture.
func inspectImage(ctx context.Context, e *Engine, cfg *engineConfig, ref string) (imageMeta, bool, error) {
	var stdout, stderr bytes.Buffer
	_, err := e.deps.runner.Run(ctx, e.isolatedSpec(cfg, []string{"image", "inspect", ref}, &stdout, &stderr))
	if err != nil {
		if ctx.Err() != nil {
			return imageMeta{}, false, ctx.Err()
		}
		if isNotFoundError(stderr.String()) {
			return imageMeta{}, false, nil
		}
		return imageMeta{}, false, fmt.Errorf("inspect image %s: %s", ref, explainEngineError(e.Name(), stderr.String(), err))
	}

	var items []imageInspect
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil || len(items) == 0 {
		return imageMeta{}, false, fmt.Errorf("parse image inspect output for %s", ref)
	}
	if items[0].Architecture != e.deps.arch {
		return imageMeta{}, false, nil
	}
	meta := imageMeta{
		size:     items[0].Size,
		envNames: make(map[string]struct{}, len(items[0].Config.Env)),
		volumes:  make(map[string]struct{}, len(items[0].Config.Volumes)),
	}
	for _, entry := range items[0].Config.Env {
		if name, _, _ := strings.Cut(entry, "="); name != "" {
			meta.envNames[name] = struct{}{}
		}
	}
	for vol := range items[0].Config.Volumes {
		meta.volumes[vol] = struct{}{}
	}
	return meta, true, nil
}

// insideProbeScript checks environment variable names (never values), active
// Linux capability bitmasks, /run/secrets entries, and engine sockets inside
// the newly started container.
const insideProbeScript = `set -u
if command -v awk >/dev/null 2>&1; then
	awk 'BEGIN{RS="\0"} {sub(/=.*/, ""); if ($0 != "") print "ENV:" $0}' /proc/self/environ
else
	env | sed 's/=.*//' | while IFS= read -r k; do
		[ -n "$k" ] && printf 'ENV:%s\n' "$k"
	done
fi
grep -E '^Cap(Prm|Eff|Bnd|Amb):' /proc/self/status || true
if [ -d /run/secrets ]; then
	ls -A /run/secrets 2>/dev/null | while IFS= read -r f; do
		[ -n "$f" ] && printf 'SECRET:%s\n' "$f"
	done
fi
for sock in /var/run/docker.sock /run/docker.sock /var/run/podman/podman.sock /run/podman/podman.sock; do
	if [ -e "$sock" ] || [ -L "$sock" ]; then
		printf 'SOCK:%s\n' "$sock"
	fi
done
`

func verifyIsolation(ctx context.Context, e *Engine, cfg *engineConfig, container string, meta imageMeta) error {
	var inspOut, inspErr bytes.Buffer
	_, err := e.deps.runner.Run(ctx, e.isolatedSpec(cfg, []string{"inspect", container}, &inspOut, &inspErr))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("inspect container for isolation check: %s", explainEngineError(e.Name(), inspErr.String(), err))
	}

	var inspected []containerInspect
	if err := json.Unmarshal(inspOut.Bytes(), &inspected); err != nil || len(inspected) == 0 {
		return fmt.Errorf("parse container inspect output for isolation check")
	}

	allowedEnv := buildAllowedEnvNames(meta)
	violations := checkInspectIsolation(inspected[0], meta, allowedEnv)

	var probeOut, probeErr bytes.Buffer
	_, err = e.deps.runner.Run(ctx, e.isolatedSpec(cfg, []string{"exec", "-u", "0", container, "sh", "-c", insideProbeScript}, &probeOut, &probeErr))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("verify isolation inside container: %s", explainCommandError(probeErr.String(), err))
	}

	violations = append(violations, checkInsideProbe(probeOut.String(), allowedEnv)...)
	if len(violations) == 0 {
		return nil
	}

	slices.Sort(violations)
	violations = slices.Compact(violations)
	return fmt.Errorf("container failed isolation checks and was removed: %s", strings.Join(violations, "; "))
}

func buildAllowedEnvNames(meta imageMeta) map[string]struct{} {
	allowed := make(map[string]struct{}, len(baseAllowedEnvNames)+len(meta.envNames))
	for k := range baseAllowedEnvNames {
		allowed[k] = struct{}{}
	}
	for k := range meta.envNames {
		allowed[k] = struct{}{}
	}
	return allowed
}

func checkInspectIsolation(c containerInspect, meta imageMeta, allowedEnv map[string]struct{}) []string {
	var violations []string
	hc := c.HostConfig

	if hc.Privileged {
		violations = append(violations, "privileged mode is enabled")
	}
	violations = append(violations, checkMounts(c.Mounts, hc.Binds, meta.volumes)...)
	violations = append(violations, checkDevices(hc.Devices, hc.DeviceCgroupRules, hc.DeviceRequests)...)
	violations = append(violations, checkNamespaces(hc.NetworkMode, hc.PidMode, hc.IpcMode, hc.UTSMode)...)
	violations = append(violations, checkPorts(hc.PublishAllPorts, hc.PortBindings, c.NetworkSettings.Ports)...)
	violations = append(violations, checkCapabilities(hc.CapAdd, hc.SecurityOpt)...)
	violations = append(violations, checkEnvNames(c.Config.Env, allowedEnv, false)...)

	return violations
}

func checkMounts(mounts []mountInspect, binds []string, imageVolumes map[string]struct{}) []string {
	var violations []string
	for _, m := range mounts {
		_, isImageVol := imageVolumes[m.Destination]
		if m.Type == "volume" && isImageVol {
			continue
		}
		dest := m.Destination
		if dest == "" {
			dest = "(unknown destination)"
		}
		violations = append(violations, "unexpected mount at "+dest)
	}
	for _, b := range binds {
		// Only report the container target path, never the host source path.
		parts := strings.Split(b, ":")
		target := "(unknown destination)"
		if len(parts) >= 2 && parts[1] != "" {
			target = parts[1]
		}
		violations = append(violations, "unexpected bind mount at "+target)
	}
	return violations
}

func checkDevices(devices []deviceInspect, rules []string, requests []any) []string {
	var violations []string
	for _, d := range devices {
		if d.PathInContainer != "" {
			violations = append(violations, "unexpected device "+d.PathInContainer)
		} else {
			violations = append(violations, "unexpected device")
		}
	}
	if len(rules) > 0 || len(requests) > 0 {
		violations = append(violations, "unexpected device access rules")
	}
	return violations
}

func checkNamespaces(networkMode, pidMode, ipcMode, utsMode string) []string {
	var violations []string
	if isSharedNamespace(networkMode) {
		violations = append(violations, "shared network namespace ("+namespaceKind(networkMode)+")")
	}
	if isSharedNamespace(pidMode) {
		violations = append(violations, "shared PID namespace ("+namespaceKind(pidMode)+")")
	}
	if isSharedNamespace(ipcMode) {
		violations = append(violations, "shared IPC namespace ("+namespaceKind(ipcMode)+")")
	}
	if isSharedNamespace(utsMode) {
		violations = append(violations, "shared UTS namespace ("+namespaceKind(utsMode)+")")
	}
	return violations
}

func isSharedNamespace(mode string) bool {
	m := strings.ToLower(strings.TrimSpace(mode))
	return m == "host" || strings.HasPrefix(m, "container:") || strings.HasPrefix(m, "ns:")
}

func namespaceKind(mode string) string {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "host" {
		return "host"
	}
	if prefix, _, ok := strings.Cut(m, ":"); ok {
		return prefix
	}
	return "shared"
}

func checkPorts(publishAll bool, bindings, active map[string][]any) []string {
	var violations []string
	if publishAll {
		violations = append(violations, "all ports are published")
	}
	for port, list := range bindings {
		if len(list) > 0 {
			violations = append(violations, "published port "+port)
		}
	}
	for port, list := range active {
		if len(list) > 0 {
			violations = append(violations, "published port "+port)
		}
	}
	return violations
}

func checkCapabilities(capAdd, securityOpt []string) []string {
	var violations []string
	allowed := make(map[string]struct{}, len(requiredCapabilities))
	for _, capName := range requiredCapabilities {
		allowed[capName] = struct{}{}
	}
	for _, raw := range capAdd {
		norm := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "CAP_")
		if norm == "" {
			continue
		}
		if _, ok := allowed[norm]; !ok {
			violations = append(violations, "unexpected capability "+norm)
		}
	}
	for _, opt := range securityOpt {
		lower := strings.ToLower(opt)
		if strings.Contains(lower, "unconfined") || strings.Contains(lower, "disable") {
			violations = append(violations, "weakened security option")
		}
	}
	return violations
}

func checkEnvNames(entries []string, allowed map[string]struct{}, allowShellBookkeeping bool) []string {
	var violations []string
	for _, entry := range entries {
		name, _, _ := strings.Cut(entry, "=")
		if name == "" {
			continue
		}
		if _, ok := allowed[name]; ok {
			continue
		}
		if allowShellBookkeeping {
			if _, ok := shellBookkeepingEnvNames[name]; ok {
				continue
			}
		}
		violations = append(violations, "unexpected environment variable "+name)
	}
	return violations
}

func checkInsideProbe(output string, allowedEnv map[string]struct{}) []string {
	var violations []string
	var envNames []string
	seenCapEff := false
	seenCapBnd := false

	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "ENV:"):
			envNames = append(envNames, strings.TrimPrefix(line, "ENV:"))
		case strings.HasPrefix(line, "SECRET:"):
			name := strings.TrimPrefix(line, "SECRET:")
			if name != "" {
				violations = append(violations, "unexpected file in /run/secrets: "+name)
			}
		case strings.HasPrefix(line, "SOCK:"):
			path := strings.TrimPrefix(line, "SOCK:")
			if path != "" {
				violations = append(violations, "container engine socket present at "+path)
			}
		case strings.HasPrefix(line, "Cap"):
			field, hexVal, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			field = strings.TrimSpace(field)
			hexVal = strings.TrimSpace(hexVal)
			if field == "CapEff" {
				seenCapEff = true
			}
			if field == "CapBnd" {
				seenCapBnd = true
			}
			mask, err := strconv.ParseUint(hexVal, 16, 64)
			if err != nil {
				violations = append(violations, "unreadable capability mask "+field)
				continue
			}
			if extra := mask &^ allowedCapMask; extra != 0 {
				violations = append(violations, fmt.Sprintf("extra Linux capabilities in %s (0x%x)", field, extra))
			}
		}
	}

	violations = append(violations, checkEnvNames(envNames, allowedEnv, true)...)
	if !seenCapEff || !seenCapBnd {
		violations = append(violations, "could not verify Linux capability mask inside container")
	}
	return violations
}

// isNotFoundError is true only when the engine answered that the image or
// container does not exist. An engine that cannot be reached says "no such file
// or directory" about its socket, which must not count.
func isNotFoundError(stderr string) bool {
	lower := strings.ToLower(stderr)
	for _, text := range []string{
		"no such image",
		"no such container",
		"no such object",
		"image not known",
		"no container with name or id",
	} {
		if strings.Contains(lower, text) {
			return true
		}
	}
	return false
}
