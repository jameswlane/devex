package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// StackReport represents a comprehensive stack report
type StackReport struct {
	GeneratedAt     time.Time     `json:"generated_at"`
	ProjectPath     string        `json:"project_path"`
	Technologies    []Technology  `json:"technologies"`
	Dependencies    []Dependency  `json:"dependencies"`
	ProjectSize     ProjectSize   `json:"project_size"`
	Recommendations []string      `json:"recommendations"`
	Issues          []string      `json:"issues"`
	Summary         ReportSummary `json:"summary"`
}

// ReportSummary provides high-level project insights
type ReportSummary struct {
	PrimaryLanguage   string `json:"primary_language"`
	ProjectType       string `json:"project_type"`
	ComplexityLevel   string `json:"complexity_level"`
	MaturityLevel     string `json:"maturity_level"`
	RecommendedAction string `json:"recommended_action"`
}

// handleReport generates comprehensive stack reports in various formats and
// returns each JSON StackReport in Result.Data for structured CLI consumption.
func (p *StackDetectorPlugin) handleReport(ctx context.Context, cc *sdk.CommandContext, items []StackDetectorItem, settings StackDetectorSettings) ([]sdk.Result, error) {
	validFormats := []string{"text", "json", "yaml"}
	targets := resolveTargets(items, settings)
	results := make([]sdk.Result, 0, len(targets))

	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return results, err
		}

		if !p.isValidFormat(target.format, validFormats) {
			err := fmt.Errorf("invalid format '%s'. Valid formats: %s", target.format, strings.Join(validFormats, ", "))
			results = append(results, sdk.Result{
				Item:   target.dir,
				Status: sdk.StatusFailed,
				Error:  err.Error(),
			})
			continue
		}

		if err := p.ValidateDirectory(target.dir); err != nil {
			results = append(results, sdk.Result{
				Item:   target.dir,
				Status: sdk.StatusFailed,
				Error:  err.Error(),
			})
			continue
		}

		if cc.Options.DryRun && target.output != "" {
			results = append(results, sdk.Result{
				Item:   target.dir,
				Status: sdk.StatusPlanned,
			})
			continue
		}

		// Progress goes to stderr so stdout carries only the report, which keeps
		// JSON and YAML output machine-readable.
		fmt.Fprintf(os.Stderr, "📄 Generating stack report for: %s\n", target.dir)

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

		report := p.generateStackReport(target.dir, analysis)
		reportJSON, err := json.Marshal(report)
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
				Data:   reportJSON,
			})
			continue
		}

		if err := p.outputReport(report, target.format, target.output); err != nil {
			wrapped := fmt.Errorf("failed to output report: %w", err)
			results = append(results, sdk.Result{
				Item:   target.dir,
				Status: sdk.StatusFailed,
				Error:  wrapped.Error(),
			})
			continue
		}

		results = append(results, sdk.Result{
			Item:   target.dir,
			Status: sdk.StatusInstalled,
			Data:   reportJSON,
		})
	}

	return results, nil
}

// isValidFormat checks if the provided format is valid
func (p *StackDetectorPlugin) isValidFormat(format string, validFormats []string) bool {
	for _, valid := range validFormats {
		if format == valid {
			return true
		}
	}
	return false
}

// generateStackReport creates a comprehensive stack report
func (p *StackDetectorPlugin) generateStackReport(dir string, analysis *ProjectAnalysis) *StackReport {
	technologies := analysis.Technologies
	if technologies == nil {
		technologies = []Technology{}
	}
	dependencies := analysis.Dependencies
	if dependencies == nil {
		dependencies = []Dependency{}
	}
	recommendations := analysis.Recommendations
	if recommendations == nil {
		recommendations = []string{}
	}
	issues := analysis.Issues
	if issues == nil {
		issues = []string{}
	}

	report := &StackReport{
		GeneratedAt:     time.Now(),
		ProjectPath:     dir,
		Technologies:    technologies,
		Dependencies:    dependencies,
		ProjectSize:     analysis.ProjectSize,
		Recommendations: recommendations,
		Issues:          issues,
		Summary:         p.generateReportSummary(analysis),
	}

	return report
}

// generateReportSummary creates high-level project insights
func (p *StackDetectorPlugin) generateReportSummary(analysis *ProjectAnalysis) ReportSummary {
	summary := ReportSummary{}

	// Determine primary language
	summary.PrimaryLanguage = p.determinePrimaryLanguage(analysis.Technologies)

	// Determine project type
	summary.ProjectType = p.determineProjectType(analysis.Technologies)

	// Assess complexity level
	summary.ComplexityLevel = p.assessComplexityLevel(analysis)

	// Assess maturity level
	summary.MaturityLevel = p.assessMaturityLevel(analysis)

	// Generate recommended action
	summary.RecommendedAction = p.generateRecommendedAction(analysis)

	return summary
}

// determinePrimaryLanguage identifies the primary programming language
func (p *StackDetectorPlugin) determinePrimaryLanguage(technologies []Technology) string {
	languagePriority := map[string]int{
		"TypeScript": 10,
		"JavaScript": 9,
		"Python":     8,
		"Go":         8,
		"Rust":       8,
		"Java":       7,
		"PHP":        6,
		"Ruby":       6,
		"Elixir":     6,
		"C++":        5,
		"C":          5,
	}

	var primaryLang string
	highestPriority := 0

	for _, tech := range technologies {
		if tech.Category == "Language" {
			if priority, exists := languagePriority[tech.Name]; exists && priority > highestPriority {
				highestPriority = priority
				primaryLang = tech.Name
			}
		}
	}

	if primaryLang != "" {
		return primaryLang
	}

	// Without a language of its own, a runtime or a build tool tells it. It does
	// not outrank a language: many projects have a package.json for their tools.
	impliedLanguage := map[string]string{
		"Node.js":              "JavaScript",
		"Python (Pipenv)":      "Python",
		"Java (Maven)":         "Java",
		"Java/Kotlin (Gradle)": "Java/Kotlin",
		"Dart/Flutter":         "Dart",
	}
	for _, tech := range technologies {
		if language, found := impliedLanguage[tech.Name]; found {
			return language
		}
	}

	return "Unknown"
}

// determineProjectType identifies the type of project
func (p *StackDetectorPlugin) determineProjectType(technologies []Technology) string {
	// Check for web frameworks
	webFrameworks := []string{"React", "Vue.js", "Angular", "Next.js", "Nuxt.js", "Express.js"}
	for _, tech := range technologies {
		for _, framework := range webFrameworks {
			if strings.Contains(tech.Name, framework) {
				return "Web Application"
			}
		}
	}

	// Check for mobile frameworks
	mobileFrameworks := []string{"Flutter", "React Native"}
	for _, tech := range technologies {
		for _, framework := range mobileFrameworks {
			if strings.Contains(tech.Name, framework) {
				return "Mobile Application"
			}
		}
	}

	// Check for containerization
	for _, tech := range technologies {
		if strings.Contains(tech.Name, "Docker") {
			return "Containerized Application"
		}
	}

	// Default categorization
	for _, tech := range technologies {
		switch tech.Category {
		case "Language":
			return "Software Library"
		case "Framework":
			return "Application"
		}
	}

	return "Unknown"
}

// assessComplexityLevel determines project complexity
func (p *StackDetectorPlugin) assessComplexityLevel(analysis *ProjectAnalysis) string {
	score := 0

	// Technology diversity
	switch {
	case len(analysis.Technologies) > 10:
		score += 3
	case len(analysis.Technologies) > 5:
		score += 2
	case len(analysis.Technologies) > 2:
		score += 1
	}

	// Project size
	switch {
	case analysis.ProjectSize.CodeFiles > 100:
		score += 3
	case analysis.ProjectSize.CodeFiles > 50:
		score += 2
	case analysis.ProjectSize.CodeFiles > 10:
		score += 1
	}

	// Dependency count
	if len(analysis.Dependencies) > 50 {
		score += 2
	} else if len(analysis.Dependencies) > 20 {
		score += 1
	}

	switch {
	case score >= 6:
		return "High"
	case score >= 3:
		return "Medium"
	default:
		return "Low"
	}
}

// assessMaturityLevel determines project maturity
func (p *StackDetectorPlugin) assessMaturityLevel(analysis *ProjectAnalysis) string {
	score := 0

	// Check for essential files and tools
	essentialTools := []string{"Git", "Docker", "ESLint", "Prettier"}
	for _, tech := range analysis.Technologies {
		for _, tool := range essentialTools {
			if strings.Contains(tech.Name, tool) {
				score++
				break
			}
		}
	}

	// Check for build systems
	buildSystems := []string{"Webpack", "Vite", "Maven", "Gradle", "Make", "CMake"}
	for _, tech := range analysis.Technologies {
		for _, build := range buildSystems {
			if strings.Contains(tech.Name, build) {
				score++
				break
			}
		}
	}

	// Penalize for issues
	score -= len(analysis.Issues)

	switch {
	case score >= 4:
		return "Mature"
	case score >= 2:
		return "Developing"
	default:
		return "Early Stage"
	}
}

// generateRecommendedAction suggests next steps
func (p *StackDetectorPlugin) generateRecommendedAction(analysis *ProjectAnalysis) string {
	if len(analysis.Issues) > 3 {
		return "Address critical issues and improve project structure"
	}

	if len(analysis.Technologies) < 3 {
		return "Consider adding essential development tools and CI/CD"
	}

	if len(analysis.Dependencies) == 0 && analysis.ProjectSize.CodeFiles > 10 {
		return "Review and document project dependencies"
	}

	return "Continue development with current stack"
}

// outputReport outputs the report in the specified format
func (p *StackDetectorPlugin) outputReport(report *StackReport, format, outputPath string) error {
	var content string
	var err error

	switch format {
	case "json":
		content, err = p.formatReportJSON(report)
	case "yaml":
		content, err = p.formatReportYAML(report)
	default: // text
		content, err = p.formatReportText(report), nil
	}

	if err != nil {
		return err
	}

	// Output to file or stdout
	if outputPath != "" {
		if err := os.WriteFile(outputPath, []byte(content), 0644); err != nil {
			return fmt.Errorf("failed to write report to file: %w", err)
		}
		fmt.Fprintf(os.Stderr, "✅ Report saved to: %s\n", outputPath)
	} else {
		fmt.Print(content)
	}

	return nil
}

// formatReportJSON formats the report as JSON
func (p *StackDetectorPlugin) formatReportJSON(report *StackReport) (string, error) {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// formatReportYAML formats the report as YAML (simplified)
func (p *StackDetectorPlugin) formatReportYAML(report *StackReport) (string, error) {
	// Simplified YAML formatting - in a real implementation, use a YAML library
	yaml := fmt.Sprintf(`generated_at: %s
project_path: %s
summary:
  primary_language: %s
  project_type: %s
  complexity_level: %s
  maturity_level: %s
  recommended_action: %s
technologies:
`,
		report.GeneratedAt.Format(time.RFC3339),
		strconv.Quote(report.ProjectPath),
		report.Summary.PrimaryLanguage,
		report.Summary.ProjectType,
		report.Summary.ComplexityLevel,
		report.Summary.MaturityLevel,
		report.Summary.RecommendedAction)

	for _, tech := range report.Technologies {
		yaml += fmt.Sprintf("  - name: %s\n    category: %s\n    confidence: %d\n",
			tech.Name, tech.Category, tech.Confidence)
	}

	yaml += fmt.Sprintf("project_size:\n  total_files: %d\n  code_files: %d\n  config_files: %d\n  document_files: %d\n  lines_of_code: %d\n",
		report.ProjectSize.TotalFiles, report.ProjectSize.CodeFiles, report.ProjectSize.ConfigFiles,
		report.ProjectSize.DocumentFiles, report.ProjectSize.LinesOfCode)
	yaml += yamlList("recommendations", report.Recommendations)
	yaml += yamlList("issues", report.Issues)

	return yaml, nil
}

// yamlList formats a list of texts. The quotes keep a colon or a path in a text
// from changing its meaning.
func yamlList(key string, items []string) string {
	if len(items) == 0 {
		return key + ": []\n"
	}
	var list strings.Builder
	list.WriteString(key + ":\n")
	for _, item := range items {
		list.WriteString("  - " + strconv.Quote(item) + "\n")
	}
	return list.String()
}

// formatReportText formats the report as human-readable text
func (p *StackDetectorPlugin) formatReportText(report *StackReport) string {
	var text strings.Builder

	text.WriteString("🚀 DevEx Stack Report\n")
	text.WriteString("====================\n\n")

	fmt.Fprintf(&text, "📅 Generated: %s\n", report.GeneratedAt.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&text, "📂 Project: %s\n\n", report.ProjectPath)

	// Summary
	text.WriteString("📋 Project Summary\n")
	text.WriteString("------------------\n")
	fmt.Fprintf(&text, "Primary Language: %s\n", report.Summary.PrimaryLanguage)
	fmt.Fprintf(&text, "Project Type: %s\n", report.Summary.ProjectType)
	fmt.Fprintf(&text, "Complexity Level: %s\n", report.Summary.ComplexityLevel)
	fmt.Fprintf(&text, "Maturity Level: %s\n", report.Summary.MaturityLevel)
	fmt.Fprintf(&text, "Recommended Action: %s\n\n", report.Summary.RecommendedAction)

	// Project size
	text.WriteString("📏 Project Metrics\n")
	text.WriteString("------------------\n")
	fmt.Fprintf(&text, "Total Files: %d\n", report.ProjectSize.TotalFiles)
	fmt.Fprintf(&text, "Code Files: %d\n", report.ProjectSize.CodeFiles)
	fmt.Fprintf(&text, "Config Files: %d\n", report.ProjectSize.ConfigFiles)
	fmt.Fprintf(&text, "Documentation Files: %d\n", report.ProjectSize.DocumentFiles)
	fmt.Fprintf(&text, "Lines of Code: %d\n\n", report.ProjectSize.LinesOfCode)

	// Technologies
	fmt.Fprintf(&text, "🔧 Technologies (%d detected)\n", len(report.Technologies))
	text.WriteString("--------------------------------\n")
	for _, tech := range report.Technologies {
		var confidence string
		switch {
		case tech.Confidence >= 9:
			confidence = "🟢 High"
		case tech.Confidence >= 7:
			confidence = "🟡 Medium"
		default:
			confidence = "🟠 Low"
		}
		fmt.Fprintf(&text, "%s - %s (%s)\n", confidence, tech.Name, tech.Category)
	}
	text.WriteString("\n")

	// Issues
	if len(report.Issues) > 0 {
		fmt.Fprintf(&text, "⚠️  Issues (%d found)\n", len(report.Issues))
		text.WriteString("-------------------\n")
		for _, issue := range report.Issues {
			fmt.Fprintf(&text, "- %s\n", issue)
		}
		text.WriteString("\n")
	}

	// Recommendations
	if len(report.Recommendations) > 0 {
		fmt.Fprintf(&text, "💡 Recommendations (%d suggestions)\n", len(report.Recommendations))
		text.WriteString("----------------------------------\n")
		for _, rec := range report.Recommendations {
			fmt.Fprintf(&text, "- %s\n", rec)
		}
		text.WriteString("\n")
	}

	text.WriteString("Generated by DevEx Stack Detector\n")

	return text.String()
}
