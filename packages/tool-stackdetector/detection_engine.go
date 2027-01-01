package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
)

// Technology represents a detected technology with its metadata
type Technology struct {
	Name        string   `json:"name"`
	Category    string   `json:"category"`
	Confidence  int      `json:"confidence"` // 1-10 scale
	Description string   `json:"description"`
	Files       []string `json:"files"`
}

// statCache provides thread-safe caching for os.Stat() calls to improve performance
type statCache struct {
	cache map[string]statResult
	mutex sync.RWMutex
}

// statResult represents a cached stat result
type statResult struct {
	info  os.FileInfo
	err   error
	isDir bool
}

// newStatCache creates a new stat cache instance
func newStatCache() *statCache {
	return &statCache{
		cache: make(map[string]statResult),
	}
}

// stat performs a cached os.Stat() call
func (sc *statCache) stat(path string) (os.FileInfo, error) {
	sc.mutex.RLock()
	if result, exists := sc.cache[path]; exists {
		sc.mutex.RUnlock()
		return result.info, result.err
	}
	sc.mutex.RUnlock()

	// Perform actual stat call
	info, err := os.Stat(path)

	// Cache the result
	sc.mutex.Lock()
	sc.cache[path] = statResult{
		info:  info,
		err:   err,
		isDir: info != nil && info.IsDir(),
	}
	sc.mutex.Unlock()

	return info, err
}

// failures returns a message for each path in dir whose lookup failed, other than
// because nothing is there.
func (sc *statCache) failures(dir string) []string {
	sc.mutex.RLock()
	defer sc.mutex.RUnlock()
	var messages []string
	for path, result := range sc.cache {
		if result.err != nil && !errors.Is(result.err, fs.ErrNotExist) {
			name, err := filepath.Rel(dir, path)
			if err != nil {
				name = path
			}
			messages = append(messages, unreadMessage(name, result.err))
		}
	}
	return messages
}

// fileExists checks if a file exists using cached stat results
func (sc *statCache) fileExists(path string) bool {
	_, err := sc.stat(path)
	return err == nil
}

// isDir checks if a path is a directory using cached stat results
func (sc *statCache) isDir(path string) bool {
	sc.mutex.RLock()
	if result, exists := sc.cache[path]; exists {
		sc.mutex.RUnlock()
		return result.isDir
	}
	sc.mutex.RUnlock()

	info, err := sc.stat(path)
	return err == nil && info.IsDir()
}

// DetectStack performs comprehensive stack detection in the given directory
func (p *StackDetectorPlugin) DetectStack(dir string) []Technology {
	technologies, _ := p.detectStack(dir)
	return technologies
}

// detectStack also returns a message for each file that it could not read, so
// that a technology missing for that reason does not pass as absent.
func (p *StackDetectorPlugin) detectStack(dir string) (detected []Technology, unread []string) {
	// Create a stat cache for this detection session
	cache := newStatCache()

	// File-based detection
	fileDetections := p.detectByFiles(dir, cache)
	detected = append(detected, fileDetections...)

	// Directory-based detection
	dirDetections := p.detectByDirectories(dir, cache)
	detected = append(detected, dirDetections...)

	// Content-based detection (for more specific technologies)
	contentDetections, unread := p.detectByContent(dir, cache)
	unread = append(unread, cache.failures(dir)...)
	detected = append(detected, contentDetections...)

	// Remove duplicates and sort by confidence
	detected = p.deduplicateAndSort(detected)

	return detected, unread
}

// sortedKeys returns the keys of a detector table in a fixed order, because the
// order of a map changes between runs.
func sortedKeys[V any](table map[string]V) []string {
	return slices.Sorted(maps.Keys(table))
}

// detectByFiles detects technologies based on the presence of specific files
func (p *StackDetectorPlugin) detectByFiles(dir string, cache *statCache) []Technology {
	var detected []Technology

	// Enhanced file detectors with categories and confidence levels
	fileDetectors := map[string]Technology{
		"package.json": {
			Name:        "Node.js",
			Category:    "Runtime",
			Confidence:  9,
			Description: "JavaScript/Node.js project with npm dependencies",
		},
		"requirements.txt": {
			Name:        "Python",
			Category:    "Language",
			Confidence:  8,
			Description: "Python project with pip dependencies",
		},
		"Pipfile": {
			Name:        "Python (Pipenv)",
			Category:    "Package Manager",
			Confidence:  9,
			Description: "Python project using Pipenv for dependency management",
		},
		"pyproject.toml": {
			Name:        "Python",
			Category:    "Language",
			Confidence:  9,
			Description: "Python project with a pyproject.toml configuration",
		},
		"Cargo.toml": {
			Name:        "Rust",
			Category:    "Language",
			Confidence:  10,
			Description: "Rust project with Cargo package manager",
		},
		"go.mod": {
			Name:        "Go",
			Category:    "Language",
			Confidence:  10,
			Description: "Go project with module dependencies",
		},
		"composer.json": {
			Name:        "PHP",
			Category:    "Language",
			Confidence:  9,
			Description: "PHP project with Composer dependencies",
		},
		"pom.xml": {
			Name:        "Java (Maven)",
			Category:    "Build System",
			Confidence:  9,
			Description: "Java project using Maven build system",
		},
		"build.gradle": {
			Name:        "Java/Kotlin (Gradle)",
			Category:    "Build System",
			Confidence:  9,
			Description: "Java or Kotlin project using Gradle build system",
		},
		"Gemfile": {
			Name:        "Ruby",
			Category:    "Language",
			Confidence:  9,
			Description: "Ruby project with Bundler dependencies",
		},
		"mix.exs": {
			Name:        "Elixir",
			Category:    "Language",
			Confidence:  10,
			Description: "Elixir project with Mix build tool",
		},
		"pubspec.yaml": {
			Name:        "Dart/Flutter",
			Category:    "Framework",
			Confidence:  10,
			Description: "Dart or Flutter project",
		},
		"Dockerfile": {
			Name:        "Docker",
			Category:    "Containerization",
			Confidence:  8,
			Description: "Containerized application using Docker",
		},
		"docker-compose.yml": {
			Name:        "Docker Compose",
			Category:    "Orchestration",
			Confidence:  8,
			Description: "Multi-container application using Docker Compose",
		},
		"docker-compose.yaml": {
			Name:        "Docker Compose",
			Category:    "Orchestration",
			Confidence:  8,
			Description: "Multi-container application using Docker Compose",
		},
		"yarn.lock": {
			Name:        "Node.js (Yarn)",
			Category:    "Package Manager",
			Confidence:  7,
			Description: "Node.js project using Yarn package manager",
		},
		"package-lock.json": {
			Name:        "Node.js (npm)",
			Category:    "Package Manager",
			Confidence:  7,
			Description: "Node.js project using npm package manager",
		},
		"tsconfig.json": {
			Name:        "TypeScript",
			Category:    "Language",
			Confidence:  9,
			Description: "TypeScript project with custom configuration",
		},
		"Makefile": {
			Name:        "Make",
			Category:    "Build System",
			Confidence:  6,
			Description: "Project using Make build system",
		},
		"CMakeLists.txt": {
			Name:        "CMake",
			Category:    "Build System",
			Confidence:  9,
			Description: "C/C++ project using CMake build system",
		},
	}

	// Check for files
	for _, file := range sortedKeys(fileDetectors) {
		tech := fileDetectors[file]
		path := filepath.Join(dir, file)
		if cache.fileExists(path) {
			tech.Files = []string{file}
			detected = append(detected, tech)
		}
	}

	return detected
}

// detectByDirectories detects technologies based on the presence of specific directories
func (p *StackDetectorPlugin) detectByDirectories(dir string, cache *statCache) []Technology {
	var detected []Technology

	dirDetectors := map[string]Technology{
		"node_modules": {
			Name:        "Node.js Dependencies",
			Category:    "Dependencies",
			Confidence:  8,
			Description: "Node.js project with installed dependencies",
		},
		".git": {
			Name:        "Git",
			Category:    "Version Control",
			Confidence:  10,
			Description: "Git version control system",
		},
		"venv": {
			Name:        "Python (venv)",
			Category:    "Virtual Environment",
			Confidence:  7,
			Description: "Python virtual environment",
		},
		"env": {
			Name:        "Python (virtualenv)",
			Category:    "Virtual Environment",
			Confidence:  6,
			Description: "Python virtual environment",
		},
		"target": {
			Name:        "Build Artifacts",
			Category:    "Build Output",
			Confidence:  5,
			Description: "Compiled build artifacts (Rust/Java/Scala)",
		},
		"dist": {
			Name:        "Distribution Build",
			Category:    "Build Output",
			Confidence:  5,
			Description: "Distribution build output",
		},
		".next": {
			Name:        "Next.js",
			Category:    "Framework",
			Confidence:  9,
			Description: "Next.js React framework",
		},
		".nuxt": {
			Name:        "Nuxt.js",
			Category:    "Framework",
			Confidence:  9,
			Description: "Nuxt.js Vue framework",
		},
		"vendor": {
			Name:        "Vendor Dependencies",
			Category:    "Dependencies",
			Confidence:  6,
			Description: "Vendor/third-party dependencies",
		},
	}

	for _, dirName := range sortedKeys(dirDetectors) {
		tech := dirDetectors[dirName]
		path := filepath.Join(dir, dirName)
		if cache.isDir(path) {
			tech.Files = []string{dirName + "/"}
			detected = append(detected, tech)
		}
	}

	return detected
}

// detectByContent performs content-based detection for more specific
// identification. It also returns a message for each file it could not read.
func (p *StackDetectorPlugin) detectByContent(dir string, cache *statCache) (detected []Technology, unread []string) {
	for _, manifest := range []struct {
		name   string
		detect func([]byte) ([]Technology, error)
	}{
		{"package.json", p.detectFromPackageJson},
		{"pyproject.toml", p.detectFromPyproject},
	} {
		if !cache.fileExists(filepath.Join(dir, manifest.name)) {
			continue
		}
		content, err := readManifest(dir, manifest.name)
		if err != nil {
			unread = append(unread, unreadMessage(manifest.name, err))
			continue
		}
		technologies, err := manifest.detect(content)
		if err != nil {
			unread = append(unread, fmt.Sprintf("Could not parse %s: %v", manifest.name, err))
			continue
		}
		detected = append(detected, technologies...)
	}

	// Check for specific configuration patterns
	detected = append(detected, p.detectFrameworkConfigs(dir, cache)...)

	return detected, unread
}

// maxManifestBytes is far more than a manifest that a person writes needs.
const maxManifestBytes = 10 << 20

// readManifest reads a file of the project. The project can be someone else's,
// so a link may not lead out of it, a pipe may not block the scan, and a huge
// file may not fill the memory.
func readManifest(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, maxManifestBytes+1))
	if err == nil && len(content) > maxManifestBytes {
		err = fmt.Errorf("larger than %d MiB", maxManifestBytes>>20)
	}
	return content, err
}

// detectFromPyproject detects Poetry from its table in pyproject.toml, a file
// that every other Python build tool uses too.
func (p *StackDetectorPlugin) detectFromPyproject(content []byte) ([]Technology, error) {
	if !poetryTable.Match(content) {
		return nil, nil
	}
	return []Technology{{
		Name:        "Python (Poetry)",
		Category:    "Package Manager",
		Confidence:  9,
		Description: "Python project using Poetry for dependency management",
		Files:       []string{"pyproject.toml"},
	}}, nil
}

var poetryTable = regexp.MustCompile(`(?m)^\s*\[tool\.poetry[\].]`)

// packageManifest holds the dependency tables of a package.json file.
type packageManifest struct {
	Dependencies         map[string]any `json:"dependencies"`
	DevDependencies      map[string]any `json:"devDependencies"`
	PeerDependencies     map[string]any `json:"peerDependencies"`
	OptionalDependencies map[string]any `json:"optionalDependencies"`
}

func (m packageManifest) has(name string) bool {
	for _, table := range []map[string]any{m.Dependencies, m.DevDependencies, m.PeerDependencies, m.OptionalDependencies} {
		if _, found := table[name]; found {
			return true
		}
	}
	return false
}

// detectFromPackageJson detects every framework that package.json depends on.
func (p *StackDetectorPlugin) detectFromPackageJson(content []byte) ([]Technology, error) {
	var manifest packageManifest
	// Node.js accepts a byte order mark at the start of the file.
	if err := json.Unmarshal(bytes.TrimPrefix(content, []byte("\xef\xbb\xbf")), &manifest); err != nil {
		return nil, err
	}

	// Look for popular frameworks in dependencies
	frameworks := map[string]Technology{
		"react": {
			Name:        "React",
			Category:    "Framework",
			Confidence:  9,
			Description: "React JavaScript library for building user interfaces",
		},
		"vue": {
			Name:        "Vue.js",
			Category:    "Framework",
			Confidence:  9,
			Description: "Vue.js progressive JavaScript framework",
		},
		"@angular/core": {
			Name:        "Angular",
			Category:    "Framework",
			Confidence:  9,
			Description: "Angular TypeScript framework",
		},
		"express": {
			Name:        "Express.js",
			Category:    "Framework",
			Confidence:  8,
			Description: "Express.js Node.js web framework",
		},
		"next": {
			Name:        "Next.js",
			Category:    "Framework",
			Confidence:  9,
			Description: "Next.js React production framework",
		},
	}

	var detected []Technology
	for _, dep := range sortedKeys(frameworks) {
		if manifest.has(dep) {
			tech := frameworks[dep]
			tech.Files = []string{"package.json"}
			detected = append(detected, tech)
		}
	}

	return detected, nil
}

// detectFrameworkConfigs detects specific framework configuration files
func (p *StackDetectorPlugin) detectFrameworkConfigs(dir string, cache *statCache) []Technology {
	var detected []Technology

	configDetectors := []struct {
		tech  Technology
		files []string
	}{
		{
			tech: Technology{
				Name:        "Webpack",
				Category:    "Build Tool",
				Confidence:  8,
				Description: "Webpack module bundler",
			},
			files: scriptConfig("webpack.config"),
		},
		{
			tech: Technology{
				Name:        "Vite",
				Category:    "Build Tool",
				Confidence:  9,
				Description: "Vite build tool",
			},
			files: scriptConfig("vite.config"),
		},
		{
			tech: Technology{
				Name:        "Rollup",
				Category:    "Build Tool",
				Confidence:  8,
				Description: "Rollup module bundler",
			},
			files: scriptConfig("rollup.config"),
		},
		{
			tech: Technology{
				Name:        "Tailwind CSS",
				Category:    "CSS Framework",
				Confidence:  8,
				Description: "Tailwind CSS utility-first framework",
			},
			files: scriptConfig("tailwind.config"),
		},
		{
			tech: Technology{
				Name:        "ESLint",
				Category:    "Linting",
				Confidence:  7,
				Description: "ESLint JavaScript linter",
			},
			files: append(rcConfig(".eslintrc"), scriptConfig("eslint.config")...),
		},
		{
			tech: Technology{
				Name:        "Prettier",
				Category:    "Code Formatting",
				Confidence:  7,
				Description: "Prettier code formatter",
			},
			files: append(rcConfig(".prettierrc"), scriptConfig("prettier.config")...),
		},
	}

	for _, detector := range configDetectors {
		for _, file := range detector.files {
			if cache.fileExists(filepath.Join(dir, file)) {
				detector.tech.Files = []string{file}
				detected = append(detected, detector.tech)
				break
			}
		}
	}

	return detected
}

// scriptConfig returns the file names of a configuration written as a script.
func scriptConfig(base string) []string {
	return withExtensions(base, ".js", ".mjs", ".cjs", ".ts", ".mts", ".cts")
}

// rcConfig returns the file names of a configuration whose extension is optional.
func rcConfig(base string) []string {
	return withExtensions(base, "", ".js", ".mjs", ".cjs", ".ts", ".json", ".json5", ".yaml", ".yml", ".toml")
}

func withExtensions(base string, extensions ...string) []string {
	files := make([]string, len(extensions))
	for i, extension := range extensions {
		files[i] = base + extension
	}
	return files
}

// deduplicateAndSort merges the files of duplicates and sorts technologies by
// confidence, then by name, so that every run gives the same order.
func (p *StackDetectorPlugin) deduplicateAndSort(technologies []Technology) []Technology {
	seen := make(map[string]int)
	var result []Technology

	for _, tech := range technologies {
		index, found := seen[tech.Name]
		if !found {
			seen[tech.Name] = len(result)
			result = append(result, tech)
			continue
		}
		files := append(slices.Clone(result[index].Files), tech.Files...)
		if tech.Confidence > result[index].Confidence {
			result[index] = tech
		}
		result[index].Files = files
	}

	slices.SortFunc(result, func(a, b Technology) int {
		return cmp.Or(cmp.Compare(b.Confidence, a.Confidence), cmp.Compare(a.Name, b.Name))
	})

	return result
}
