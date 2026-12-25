package devcontainer

import (
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// ImagePlatform derives the Linux platform.DetectionResult represented by a
// container image reference without making network or Docker calls. When the
// image name does not identify Debian or Ubuntu, Distribution and Version are
// empty, and so is Architecture unless the name states it.
func ImagePlatform(image string) platform.DetectionResult {
	ref := strings.ToLower(strings.TrimSpace(image))
	if idx := strings.IndexByte(ref, '@'); idx >= 0 {
		ref = ref[:idx]
	}
	repo, tag := splitImageRepoTag(ref)
	parts := strings.Split(repo, "/")
	repoName := parts[len(parts)-1]
	parentNamespace := ""
	if len(parts) >= 2 {
		parentNamespace = parts[len(parts)-2]
	}

	var tokens []string
	if tag != "" {
		tokens = strings.Split(tag, "-")
	}

	arch := imageArch(parentNamespace, tokens)
	distro, version := imageDistroVersion(repoName, tokens)
	if arch == "" && distro != "" {
		// Debian and Ubuntu images are multi-arch; Docker builds them for the
		// host CPU unless told otherwise.
		arch = types.CatalogArch()
	}

	res := platform.DetectionResult{
		OS:           "linux",
		Distribution: distro,
		Version:      version,
		Architecture: arch,
	}
	if distro == "ubuntu" {
		res.DistributionLike = []string{"debian"}
	}
	return res
}

func splitImageRepoTag(ref string) (repo, tag string) {
	lastSlash := strings.LastIndexByte(ref, '/')
	lastColon := strings.LastIndexByte(ref, ':')
	if lastColon > lastSlash {
		return ref[:lastColon], ref[lastColon+1:]
	}
	return ref, ""
}

// imageArch returns the architecture the image name states, or "".
func imageArch(namespace string, tokens []string) string {
	switch namespace {
	case "amd64":
		return "amd64"
	case "arm64v8":
		return "arm64"
	case "arm32v5", "arm32v6", "arm32v7":
		return "arm"
	case "i386":
		return "386"
	}
	for _, tok := range tokens {
		switch tok {
		case "amd64":
			return "amd64"
		case "arm64", "arm64v8":
			return "arm64"
		}
	}
	return ""
}

func imageDistroVersion(repoName string, tokens []string) (distro, version string) {
	if repoName == "debian" || repoName == "ubuntu" {
		if len(tokens) == 0 {
			return repoName, ""
		}
		if v := parseKnownRelease(repoName, tokens[0]); v != "" {
			return repoName, v
		}
		for _, tok := range tokens {
			if d, v, ok := platform.ReleaseForCodename(tok); ok && d == repoName {
				return repoName, v
			}
		}
		return repoName, ""
	}

	for _, tok := range tokens {
		if d, v, ok := platform.ReleaseForCodename(tok); ok {
			return d, v
		}
	}
	for i, tok := range tokens {
		if tok == "debian" || tok == "ubuntu" {
			if i+1 < len(tokens) {
				if v := parseKnownRelease(tok, tokens[i+1]); v != "" {
					return tok, v
				}
			}
			return tok, ""
		}
		for _, prefix := range []string{"debian", "ubuntu"} {
			if suffix, ok := strings.CutPrefix(tok, prefix); ok && suffix != "" {
				if v := parseKnownRelease(prefix, suffix); v != "" {
					return prefix, v
				}
				if isVersionLike(suffix) {
					return prefix, ""
				}
			}
		}
	}
	return "", ""
}

func parseKnownRelease(distro, token string) string {
	switch distro {
	case "debian":
		major, rest, hasDot := strings.Cut(token, ".")
		if !isDigits(major) {
			return ""
		}
		if hasDot && !isDigits(rest) {
			return ""
		}
		if platform.IsKnownRelease("debian", major) {
			return major
		}
		return ""
	case "ubuntu":
		if platform.IsKnownRelease("ubuntu", token) {
			return token
		}
		return ""
	default:
		return ""
	}
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isVersionLike(s string) bool {
	if s == "" || s[0] < '0' || s[0] > '9' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && c != '.' {
			return false
		}
	}
	return true
}

// selectOption picks the install option for app on target. When target has no
// known distribution, only options that match both Debian and Ubuntu, whatever
// the release, are considered.
func selectOption(app types.CrossPlatformApp, target platform.DetectionResult) (types.InstallOption, bool) {
	if target.Distribution != "" {
		return app.SelectedOptionForPlatform("linux", target)
	}
	debian, ubuntu := target, target
	debian.Distribution, ubuntu.Distribution = "debian", "ubuntu"
	var shared []types.InstallOption
	for _, opt := range app.Install {
		if opt.MatchesHost("linux", debian) && opt.MatchesHost("linux", ubuntu) {
			shared = append(shared, opt)
		}
	}
	app.Install = shared
	return app.SelectedOptionForPlatform("linux", debian)
}
