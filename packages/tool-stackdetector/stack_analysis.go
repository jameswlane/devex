package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// ProjectAnalysis represents comprehensive project analysis results
type ProjectAnalysis struct {
	Technologies    []Technology `json:"technologies"`
	Dependencies    []Dependency `json:"dependencies"`
	ProjectSize     ProjectSize  `json:"project_size"`
	Recommendations []string     `json:"recommendations"`
	Issues          []string     `json:"issues"`
}

// Dependency represents a project dependency
type Dependency struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Type    string `json:"type"`   // "direct", "dev", "peer"
	Source  string `json:"source"` // file where found
}

// ProjectSize represents project size metrics
type ProjectSize struct {
	TotalFiles    int `json:"total_files"`
	CodeFiles     int `json:"code_files"`
	ConfigFiles   int `json:"config_files"`
	DocumentFiles int `json:"document_files"`
	LinesOfCode   int `json:"lines_of_code"`
}

// handleAnalyze performs deep project analysis and returns structured results per item.
func (p *StackDetectorPlugin) handleAnalyze(ctx context.Context, cc *sdk.CommandContext, items []StackDetectorItem, settings StackDetectorSettings) ([]sdk.Result, error) {
	targets := resolveTargets(items, settings)
	results := make([]sdk.Result, 0, len(targets))

	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return results, err
		}

		if err := p.ValidateDirectory(target.dir); err != nil {
			results = append(results, sdk.Result{
				Item:   target.dir,
				Status: sdk.StatusFailed,
				Error:  err.Error(),
			})
			continue
		}

		analysis, err := p.performProjectAnalysis(ctx, target.dir)
		if err != nil {
			wrapped := fmt.Errorf("failed to analyze project: %w", err)
			results = append(results, sdk.Result{
				Item:   target.dir,
				Status: sdk.StatusFailed,
				Error:  wrapped.Error(),
			})
			continue
		}

		payload, err := json.Marshal(analysis)
		if err != nil {
			results = append(results, sdk.Result{
				Item:   target.dir,
				Status: sdk.StatusFailed,
				Error:  err.Error(),
			})
			continue
		}

		if cc.Options.DryRun {
			results = append(results, sdk.Result{
				Item:   target.dir,
				Status: sdk.StatusPlanned,
				Data:   payload,
			})
			continue
		}

		fmt.Printf("🔬 Analyzing project structure in: %s\n", target.dir)
		p.displayAnalysisResults(analysis, settings.Verbose)

		results = append(results, sdk.Result{
			Item:   target.dir,
			Status: sdk.StatusInstalled,
			Data:   payload,
		})
	}

	return results, nil
}

// performProjectAnalysis conducts comprehensive project analysis
func (p *StackDetectorPlugin) performProjectAnalysis(ctx context.Context, dir string) (*ProjectAnalysis, error) {
	analysis := &ProjectAnalysis{}

	// Technology detection
	technologies, unread := p.detectStack(dir)
	analysis.Technologies = technologies

	// Dependency analysis
	dependencies, unreadDependencies := p.analyzeDependencies(dir)
	analysis.Dependencies = dependencies
	unread = append(unread, unreadDependencies...)

	// Project size analysis
	size, skipped, err := p.analyzeProjectSize(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("project size analysis failed: %w", err)
	}
	analysis.ProjectSize = size
	if len(skipped) > 0 {
		unread = append(unread, skippedMessage(skipped))
	}

	// Detection and dependency analysis can read the same file.
	slices.Sort(unread)
	unread = slices.Compact(unread)
	warnUnread(unread)

	// Generate recommendations
	analysis.Recommendations = p.generateRecommendations(dir, analysis)

	// Identify issues
	analysis.Issues = append(p.identifyIssues(dir, analysis), unread...)

	return analysis, nil
}

// unreadMessage says which file of the project could not be read, and why.
func unreadMessage(name string, err error) string {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) { // it repeats the path
		err = pathErr.Err
	}
	return fmt.Sprintf("Could not read %s: %v", name, err)
}

// maxSkippedNames limits how many skipped entries a message names.
const maxSkippedNames = 3

// skippedMessage says that the project size leaves out unreadable entries.
func skippedMessage(skipped []string) string {
	names := strings.Join(skipped[:min(len(skipped), maxSkippedNames)], ", ")
	if more := len(skipped) - maxSkippedNames; more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	return "The project size is incomplete, because these could not be read: " + names
}

// warnUnread reports unreadable files on stderr, which keeps stdout for reports.
func warnUnread(messages []string) {
	for _, message := range messages {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", message)
	}
}

// analyzeDependencies extracts the project dependencies. It also returns a
// message for each dependency file that it could not read.
func (p *StackDetectorPlugin) analyzeDependencies(dir string) (dependencies []Dependency, unread []string) {
	depAnalyzers := map[string]func(string) ([]Dependency, error){
		"package.json":     p.analyzePackageJson,
		"requirements.txt": p.analyzeRequirementsTxt,
		"go.mod":           p.analyzeGoMod,
		"Cargo.toml":       p.analyzeCargoToml,
		"Gemfile":          p.analyzeGemfile,
	}

	for _, file := range sortedKeys(depAnalyzers) {
		path := filepath.Join(dir, file)
		_, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var deps []Dependency
		if err == nil {
			deps, err = depAnalyzers[file](path)
		}
		if err != nil {
			unread = append(unread, unreadMessage(file, err))
			continue
		}
		dependencies = append(dependencies, deps...)
	}

	return dependencies, unread
}

// analyzePackageJson extracts dependencies from package.json
func (p *StackDetectorPlugin) analyzePackageJson(path string) ([]Dependency, error) {
	content, err := readManifest(filepath.Split(path))
	if err != nil {
		return nil, err
	}

	var dependencies []Dependency

	// Simple parsing - in a real implementation, use JSON parsing
	contentStr := string(content)

	// Extract dependencies section (simplified)
	if strings.Contains(contentStr, "\"dependencies\"") {
		// This is a simplified approach - proper JSON parsing would be better
		dependencies = append(dependencies, Dependency{
			Name:   "package.json dependencies",
			Type:   "direct",
			Source: "package.json",
		})
	}

	return dependencies, nil
}

// analyzeRequirementsTxt extracts dependencies from requirements.txt
func (p *StackDetectorPlugin) analyzeRequirementsTxt(path string) ([]Dependency, error) {
	content, err := readManifest(filepath.Split(path))
	if err != nil {
		return nil, err
	}

	var dependencies []Dependency
	for line := range strings.Lines(string(content)) {
		line = strings.TrimSpace(line)
		// A line that starts with a dash is an option for pip, such as "-r".
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
			continue
		}
		name, version := line, ""
		if match := requirement.FindStringSubmatch(line); match != nil {
			name, version = match[1], match[2]
		}
		dependencies = append(dependencies, Dependency{
			Name:    name,
			Version: version,
			Type:    "direct",
			Source:  "requirements.txt",
		})
	}

	return dependencies, nil
}

// requirement matches a package name with its extras and, for an exact pin, the
// version. Other lines, such as URLs, do not match.
var requirement = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(?:\[[^\]]*\])?\s*(?:={2,3}\s*([^\s;,#]+)|[<>!~=;@(#]|$)`)

// analyzeGoMod extracts dependencies from go.mod
func (p *StackDetectorPlugin) analyzeGoMod(path string) ([]Dependency, error) {
	// Simplified implementation
	return []Dependency{{
		Name:   "go.mod dependencies",
		Type:   "module",
		Source: "go.mod",
	}}, nil
}

// analyzeCargoToml extracts dependencies from Cargo.toml
func (p *StackDetectorPlugin) analyzeCargoToml(path string) ([]Dependency, error) {
	// Simplified implementation
	return []Dependency{{
		Name:   "Cargo.toml dependencies",
		Type:   "crate",
		Source: "Cargo.toml",
	}}, nil
}

// analyzeGemfile extracts dependencies from Gemfile
func (p *StackDetectorPlugin) analyzeGemfile(path string) ([]Dependency, error) {
	// Simplified implementation
	return []Dependency{{
		Name:   "Gemfile dependencies",
		Type:   "gem",
		Source: "Gemfile",
	}}, nil
}

// analyzeProjectSize counts the files and the lines of code of a project. An
// unreadable entry inside the project does not stop the count, and is returned
// in skipped. An unreadable project folder is an error.
func (p *StackDetectorPlugin) analyzeProjectSize(ctx context.Context, dir string) (size ProjectSize, skipped []string, err error) {
	// WalkDir does not follow links, not even for the project folder itself.
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return size, nil, unreadableDirectory(dir, err)
	}
	skip := func(path string) {
		if relative, relErr := filepath.Rel(root, path); relErr == nil {
			path = relative
		}
		skipped = append(skipped, path)
	}

	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			if path == root {
				return unreadableDirectory(dir, err)
			}
			skip(path)
			return nil //nolint:nilerr // one unreadable entry must not stop the count
		}

		// The name of the project folder itself does not matter.
		if entry.IsDir() {
			if path != root && ignoredFolder(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}

		size.TotalFiles++

		switch filepath.Ext(entry.Name()) {
		case ".js", ".ts", ".py", ".go", ".rs", ".rb", ".java", ".kt", ".c", ".cpp", ".h", ".hpp":
			size.CodeFiles++
			// Opening a pipe would block, and a link can leave the project.
			if !entry.Type().IsRegular() {
				return nil
			}
			lines, err := countLines(path)
			if err != nil {
				skip(path)
				return nil //nolint:nilerr // one unreadable entry must not stop the count
			}
			size.LinesOfCode += lines
		case ".json", ".yaml", ".yml", ".toml", ".xml", ".ini", ".cfg":
			size.ConfigFiles++
		case ".md", ".txt", ".rst", ".doc", ".docx":
			size.DocumentFiles++
		}

		return nil
	})

	return size, skipped, err
}

// ignoredFolder reports whether a folder holds hidden or generated files, or the
// code of other projects.
func ignoredFolder(name string) bool {
	return strings.HasPrefix(name, ".") || slices.Contains([]string{"node_modules", "vendor", "target", "dist"}, name)
}

// countLines counts the lines of a file, with or without a final line break.
func countLines(path string) (int, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = file.Close() }()

	lines := 0
	unfinished := false // the last line has no line break
	buffer := make([]byte, 32*1024)
	for {
		n, err := file.Read(buffer)
		if n > 0 {
			lines += bytes.Count(buffer[:n], []byte{'\n'})
			unfinished = !bytes.HasSuffix(buffer[:n], []byte{'\n'})
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	if unfinished {
		lines++
	}
	return lines, nil
}

// hasCI reports whether the project has the configuration of a CI service.
func hasCI(dir string) bool {
	for _, name := range []string{
		".gitlab-ci.yml", ".circleci", ".travis.yml", ".buildkite", ".drone.yml", ".woodpecker", ".woodpecker.yml",
		".forgejo/workflows", ".gitea/workflows", "Jenkinsfile", "azure-pipelines.yml", "bitbucket-pipelines.yml",
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	// GitHub keeps the folder when the last workflow is deleted from it.
	workflows, err := os.ReadDir(filepath.Join(dir, ".github", "workflows"))
	if err != nil { // a folder that can't be read is no reason to recommend CI
		return !errors.Is(err, fs.ErrNotExist)
	}
	return slices.ContainsFunc(workflows, func(file fs.DirEntry) bool {
		return slices.Contains([]string{".yml", ".yaml"}, filepath.Ext(file.Name()))
	})
}

// generateRecommendations creates recommendations based on analysis
func (p *StackDetectorPlugin) generateRecommendations(dir string, analysis *ProjectAnalysis) []string {
	var recommendations []string

	// Analyze technology combinations
	hasDocker := false
	hasLinting := false

	for _, tech := range analysis.Technologies {
		if strings.Contains(strings.ToLower(tech.Name), "docker") {
			hasDocker = true
		}
		if strings.Contains(strings.ToLower(tech.Name), "eslint") ||
			strings.Contains(strings.ToLower(tech.Name), "prettier") {
			hasLinting = true
		}
	}

	// Generate recommendations
	if !hasDocker && analysis.ProjectSize.CodeFiles > 10 {
		recommendations = append(recommendations, "Consider containerizing your application with Docker")
	}

	if !hasLinting && analysis.ProjectSize.CodeFiles > 5 {
		recommendations = append(recommendations, "Add code linting tools (ESLint, Prettier, etc.) for better code quality")
	}

	if !hasCI(dir) {
		recommendations = append(recommendations, "Set up continuous integration (CI/CD) pipeline")
	}

	if len(analysis.Technologies) > 5 {
		recommendations = append(recommendations, "Consider simplifying your tech stack to reduce complexity")
	}

	return recommendations
}

// identifyIssues identifies potential issues in the project
func (p *StackDetectorPlugin) identifyIssues(dir string, analysis *ProjectAnalysis) []string {
	var issues []string

	// Check for common issues
	if analysis.ProjectSize.TotalFiles > 1000 {
		issues = append(issues, "Large project size may impact build and development performance")
	}

	// Check for dependency conflicts
	depFiles := 0
	for _, tech := range analysis.Technologies {
		if tech.Category == "Package Manager" {
			depFiles++
		}
	}

	if depFiles > 2 {
		issues = append(issues, "Multiple package managers detected - this may cause dependency conflicts")
	}

	// Check for missing essential files
	essentialFiles := []string{"README.md", ".gitignore"}
	for _, file := range essentialFiles {
		path := filepath.Join(dir, file)
		switch _, err := os.Stat(path); {
		case errors.Is(err, fs.ErrNotExist):
			issues = append(issues, fmt.Sprintf("Missing %s file", file))
		case err != nil:
			issues = append(issues, unreadMessage(file, err))
		}
	}

	return issues
}

// displayAnalysisResults formats and displays the analysis results
func (p *StackDetectorPlugin) displayAnalysisResults(analysis *ProjectAnalysis, verbose bool) {
	fmt.Printf("📊 Analysis Results:\n\n")

	// Project size
	fmt.Printf("📏 Project Size:\n")
	fmt.Printf("  Total Files: %d\n", analysis.ProjectSize.TotalFiles)
	fmt.Printf("  Code Files: %d\n", analysis.ProjectSize.CodeFiles)
	fmt.Printf("  Config Files: %d\n", analysis.ProjectSize.ConfigFiles)
	fmt.Printf("  Documentation: %d\n", analysis.ProjectSize.DocumentFiles)
	fmt.Printf("  Lines of Code: %d\n", analysis.ProjectSize.LinesOfCode)
	fmt.Println()

	// Technologies (summary if not verbose)
	if verbose {
		fmt.Printf("🔧 Technologies (%d detected):\n", len(analysis.Technologies))
		for _, tech := range analysis.Technologies {
			confidence := p.getConfidenceEmoji(tech.Confidence)
			fmt.Printf("  %s %s (%s)\n", confidence, tech.Name, tech.Category)
			if tech.Description != "" {
				fmt.Printf("     %s\n", tech.Description)
			}
		}
	} else {
		fmt.Printf("🔧 Technologies: %d detected (use --verbose for details)\n", len(analysis.Technologies))
	}
	fmt.Println()

	// Dependencies
	if len(analysis.Dependencies) > 0 {
		fmt.Printf("📦 Dependencies (%d found):\n", len(analysis.Dependencies))
		if verbose {
			for _, dep := range analysis.Dependencies {
				fmt.Printf("  - %s", dep.Name)
				if dep.Version != "" {
					fmt.Printf(" (%s)", dep.Version)
				}
				fmt.Printf(" [%s]\n", dep.Source)
			}
		} else {
			fmt.Printf("  Use --verbose to see detailed dependency information\n")
		}
		fmt.Println()
	}

	// Issues
	if len(analysis.Issues) > 0 {
		fmt.Printf("⚠️  Issues Found:\n")
		for _, issue := range analysis.Issues {
			fmt.Printf("  - %s\n", issue)
		}
		fmt.Println()
	}

	// Recommendations
	if len(analysis.Recommendations) > 0 {
		fmt.Printf("💡 Recommendations:\n")
		for _, rec := range analysis.Recommendations {
			fmt.Printf("  - %s\n", rec)
		}
		fmt.Println()
	}

	fmt.Println("📄 Use 'stackdetector report' to generate a comprehensive report")
}
