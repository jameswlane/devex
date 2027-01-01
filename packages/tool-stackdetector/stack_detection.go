package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// DetectResult is the structured data returned per directory by the detect command.
type DetectResult struct {
	ProjectPath  string       `json:"project_path"`
	Technologies []Technology `json:"technologies"`
}

// handleDetect performs basic stack detection and returns structured results per item.
func (p *StackDetectorPlugin) handleDetect(ctx context.Context, cc *sdk.CommandContext, items []StackDetectorItem, settings StackDetectorSettings) ([]sdk.Result, error) {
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

		technologies, unread := p.detectStack(target.dir)
		warnUnread(unread)
		if technologies == nil {
			technologies = []Technology{}
		}

		payload, err := json.Marshal(DetectResult{
			ProjectPath:  target.dir,
			Technologies: technologies,
		})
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

		fmt.Printf("🔍 Detecting development stack in: %s\n", target.dir)
		if len(technologies) == 0 {
			fmt.Println("❌ No recognizable technology stack detected")
			fmt.Println("💡 This might be a new project or use uncommon technologies")
		} else {
			p.displayDetectionResults(technologies)
		}

		results = append(results, sdk.Result{
			Item:   target.dir,
			Status: sdk.StatusInstalled,
			Data:   payload,
		})
	}

	return results, nil
}

// ValidateDirectory ensures the target directory exists, can be listed, and lets
// its files be looked up. Without these, a scan would report an empty project.
func (p *StackDetectorPlugin) ValidateDirectory(dir string) error {
	absPath, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("invalid directory path: %w", err)
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return fmt.Errorf("cannot access directory '%s': %w", dir, err)
	}

	if !info.IsDir() {
		return fmt.Errorf("'%s' is not a directory", dir)
	}

	if err := checkReadable(absPath); err != nil {
		return unreadableDirectory(dir, err)
	}

	return nil
}

// unreadableDirectory names the directory once, without the path in err.
func unreadableDirectory(dir string, err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("cannot read directory '%s': %w", dir, err)
}

// checkReadable fails when the files of a directory cannot be listed, which
// needs the read permission, or looked up, which needs the search permission.
func checkReadable(dir string) error {
	folder, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	if _, err := folder.Readdirnames(1); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	// Join would drop the final dot, and the lookup of the dot needs the
	// search permission.
	_, err = os.Stat(dir + string(filepath.Separator) + ".")
	return err
}

// displayDetectionResults formats and displays the detection results
func (p *StackDetectorPlugin) displayDetectionResults(technologies []Technology) {
	fmt.Printf("✅ Detected %d technologies:\n\n", len(technologies))

	// Group by category
	categories := make(map[string][]Technology)
	for _, tech := range technologies {
		categories[tech.Category] = append(categories[tech.Category], tech)
	}

	// Display by category
	categoryOrder := []string{"Language", "Runtime", "Framework", "Build System", "Package Manager", "Build Tool", "CSS Framework", "Containerization", "Orchestration", "Version Control", "Dependencies", "Build Output", "Virtual Environment", "Linting", "Code Formatting"}

	for _, category := range categoryOrder {
		if techs, exists := categories[category]; exists {
			fmt.Printf("📂 %s:\n", category)
			for _, tech := range techs {
				confidence := p.getConfidenceEmoji(tech.Confidence)
				fmt.Printf("  %s %s\n", confidence, tech.Name)
				if tech.Description != "" {
					fmt.Printf("     %s\n", tech.Description)
				}
			}
			fmt.Println()
		}
	}

	// Handle any remaining categories not in the predefined order
	for category, techs := range categories {
		inOrder := false
		for _, orderedCategory := range categoryOrder {
			if category == orderedCategory {
				inOrder = true
				break
			}
		}
		if !inOrder {
			fmt.Printf("📂 %s:\n", category)
			for _, tech := range techs {
				confidence := p.getConfidenceEmoji(tech.Confidence)
				fmt.Printf("  %s %s\n", confidence, tech.Name)
				if tech.Description != "" {
					fmt.Printf("     %s\n", tech.Description)
				}
			}
			fmt.Println()
		}
	}

	fmt.Println("💡 Use 'stackdetector analyze' for detailed project analysis")
	fmt.Println("📄 Use 'stackdetector report' to generate a comprehensive report")
}

// getConfidenceEmoji returns an emoji representing the confidence level
func (p *StackDetectorPlugin) getConfidenceEmoji(confidence int) string {
	switch {
	case confidence >= 9:
		return "🟢" // High confidence
	case confidence >= 7:
		return "🟡" // Medium confidence
	case confidence >= 5:
		return "🟠" // Low-medium confidence
	default:
		return "🔴" // Low confidence
	}
}
