package help

import (
	"cmp"
	"embed"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

//go:embed docs/*.md docs/commands/*.md
var helpFiles embed.FS

// HelpTopic represents a help topic with metadata
type HelpTopic struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Category    string   `json:"category"`
	Keywords    []string `json:"keywords"`
	FilePath    string   `json:"file_path"`
	Context     string   `json:"context"` // command, tui, error, getting-started
	Priority    int      `json:"priority"`
	Description string   `json:"description"`
}

// HelpManager manages the help system
type HelpManager struct {
	topics   map[string]*HelpTopic
	renderer *glamour.TermRenderer
	style    glamour.TermRendererOption
	plain    bool // the output is not a terminal
}

// HelpContext represents different contexts where help can be accessed
type HelpContext string

const (
	ContextCommand         HelpContext = "command"
	ContextGettingStarted  HelpContext = "getting-started"
	ContextConfiguration   HelpContext = "configuration"
	ContextTroubleshooting HelpContext = "troubleshooting"
)

func isTerminalWriter(out io.Writer) bool {
	file, ok := out.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// NewHelpManager selects the Markdown style for the command's output writer.
func NewHelpManager(out io.Writer) (*HelpManager, error) {
	style := glamour.WithStandardStyle("notty")
	plain := !isTerminalWriter(out)
	if !plain {
		style = glamour.WithStandardStyle("light")
		if lipgloss.HasDarkBackground(os.Stdin, os.Stdout) {
			style = glamour.WithStandardStyle("dark")
		}
	}
	renderer, err := glamour.NewTermRenderer(
		style,
		glamour.WithWordWrap(80),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create markdown renderer: %w", err)
	}

	hm := &HelpManager{
		topics:   make(map[string]*HelpTopic),
		renderer: renderer,
		style:    style,
		plain:    plain,
	}

	if err := hm.loadTopics(); err != nil {
		return nil, fmt.Errorf("failed to load help topics: %w", err)
	}

	return hm, nil
}

// SetWidth sets the rendering width for the help content
func (hm *HelpManager) SetWidth(width int) {
	// Create new renderer with updated width
	renderer, err := glamour.NewTermRenderer(
		hm.style,
		glamour.WithWordWrap(width),
	)
	if err == nil {
		hm.renderer = renderer
	}
}

// GetTopic retrieves a help topic by ID
func (hm *HelpManager) GetTopic(id string) (*HelpTopic, error) {
	topic, exists := hm.topics[id]
	if !exists {
		return nil, fmt.Errorf("help topic '%s' not found", id)
	}
	return topic, nil
}

// RenderTopic renders a help topic as markdown
func (hm *HelpManager) RenderTopic(id string) (string, error) {
	topic, err := hm.GetTopic(id)
	if err != nil {
		return "", err
	}

	content, err := helpFiles.ReadFile(topic.FilePath)
	if err != nil {
		return "", fmt.Errorf("failed to read help file %s: %w", topic.FilePath, err)
	}

	rendered, err := hm.renderer.Render(string(content))
	if err != nil {
		return "", fmt.Errorf("failed to render markdown: %w", err)
	}

	if hm.plain {
		// Glamour writes style resets even in its "notty" style.
		return ansi.Strip(rendered), nil
	}
	return rendered, nil
}

// categoryOrder defines the display order for built-in help categories.
// Unknown categories sort after these in alphabetical order.
var categoryOrder = []string{
	"Getting Started",
	"Commands",
	"Configuration",
	"Reference",
	"Help",
}

func categoryRank(category string) int {
	for i, c := range categoryOrder {
		if c == category {
			return i
		}
	}
	return len(categoryOrder)
}

func compareCategories(a, b string) int {
	if ra, rb := categoryRank(a), categoryRank(b); ra != rb {
		return cmp.Compare(ra, rb)
	}
	return cmp.Compare(a, b)
}

// SortCategories orders categories with Getting Started first, then the other
// built-in categories, and unknown categories last in alphabetical order.
func SortCategories(categories []string) {
	slices.SortFunc(categories, compareCategories)
}

func priorityRank(priority int) int {
	if priority <= 0 {
		return math.MaxInt
	}
	return priority
}

func compareTopicsByPriority(a, b *HelpTopic) int {
	if c := cmp.Compare(priorityRank(a.Priority), priorityRank(b.Priority)); c != 0 {
		return c
	}
	if c := compareCategories(a.Category, b.Category); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

func compareTopicsForDisplay(a, b *HelpTopic) int {
	if c := compareCategories(a.Category, b.Category); c != 0 {
		return c
	}
	return compareTopicsByPriority(a, b)
}

// SearchTopics searches for help topics by keyword or title
func (hm *HelpManager) SearchTopics(query string) []*HelpTopic {
	query = strings.ToLower(query)
	type match struct {
		topic      *HelpTopic
		titleMatch bool
	}
	var matches []match

	for _, topic := range hm.topics {
		// Check title
		if strings.Contains(strings.ToLower(topic.Title), query) {
			matches = append(matches, match{topic: topic, titleMatch: true})
			continue
		}

		// Check keywords
		for _, keyword := range topic.Keywords {
			if strings.Contains(strings.ToLower(keyword), query) {
				matches = append(matches, match{topic: topic})
				break
			}
		}
	}

	slices.SortFunc(matches, func(a, b match) int {
		if a.titleMatch != b.titleMatch {
			if a.titleMatch {
				return -1
			}
			return 1
		}
		return compareTopicsForDisplay(a.topic, b.topic)
	})

	results := make([]*HelpTopic, len(matches))
	for i, m := range matches {
		results[i] = m.topic
	}
	return results
}

// GetTopicsByContext retrieves help topics for a specific context
func (hm *HelpManager) GetTopicsByContext(context HelpContext) []*HelpTopic {
	var results []*HelpTopic

	for _, topic := range hm.topics {
		if topic.Context == string(context) {
			results = append(results, topic)
		}
	}

	slices.SortFunc(results, compareTopicsByPriority)
	return results
}

// GetTopicsByCategory retrieves help topics by category
func (hm *HelpManager) GetTopicsByCategory(category string) []*HelpTopic {
	var results []*HelpTopic

	for _, topic := range hm.topics {
		if topic.Category == category {
			results = append(results, topic)
		}
	}

	slices.SortFunc(results, compareTopicsByPriority)
	return results
}

// ListTopics returns all available help topics in display order.
func (hm *HelpManager) ListTopics() []*HelpTopic {
	topics := make([]*HelpTopic, 0, len(hm.topics))
	for _, topic := range hm.topics {
		topics = append(topics, topic)
	}
	slices.SortFunc(topics, compareTopicsForDisplay)
	return topics
}

// GetCategories returns all available categories in display order.
func (hm *HelpManager) GetCategories() []string {
	categories := make(map[string]bool)
	for _, topic := range hm.topics {
		categories[topic.Category] = true
	}

	result := make([]string, 0, len(categories))
	for category := range categories {
		result = append(result, category)
	}
	SortCategories(result)
	return result
}

// loadTopics loads all help topics from embedded files
func (hm *HelpManager) loadTopics() error {
	// Define topics metadata - in a real implementation, this could be loaded from a JSON file
	topics := []*HelpTopic{
		{
			ID:          "overview",
			Title:       "DevEx Overview",
			Category:    "Getting Started",
			Keywords:    []string{"overview", "introduction", "start", "begin"},
			FilePath:    "docs/overview.md",
			Context:     string(ContextGettingStarted),
			Priority:    1,
			Description: "Introduction to DevEx and its core concepts",
		},
		{
			ID:          "installation",
			Title:       "Installation Guide",
			Category:    "Getting Started",
			Keywords:    []string{"install", "setup", "download"},
			FilePath:    "docs/installation.md",
			Context:     string(ContextGettingStarted),
			Priority:    2,
			Description: "How to install and set up DevEx",
		},
		{
			ID:          "quick-start",
			Title:       "Quick Start Guide",
			Category:    "Getting Started",
			Keywords:    []string{"quick", "start", "tutorial", "guide"},
			FilePath:    "docs/quick-start.md",
			Context:     string(ContextGettingStarted),
			Priority:    3,
			Description: "Get started with DevEx in minutes",
		},
		{
			ID:          "commands",
			Title:       "Command Reference",
			Category:    "Reference",
			Keywords:    []string{"commands", "cli", "reference"},
			FilePath:    "docs/commands.md",
			Context:     string(ContextCommand),
			Priority:    4,
			Description: "Complete reference for all DevEx commands",
		},
		{
			ID:          "init",
			Title:       "devex init",
			Category:    "Commands",
			Keywords:    []string{"init", "initialize", "setup"},
			FilePath:    "docs/commands/init.md",
			Context:     string(ContextCommand),
			Priority:    5,
			Description: "Initialize a new DevEx configuration",
		},
		{
			ID:          "install",
			Title:       "devex install",
			Category:    "Commands",
			Keywords:    []string{"install", "package", "app"},
			FilePath:    "docs/commands/install.md",
			Context:     string(ContextCommand),
			Priority:    6,
			Description: "Install applications using DevEx",
		},
		{
			ID:          "config",
			Title:       "devex config",
			Category:    "Commands",
			Keywords:    []string{"config", "configuration", "settings"},
			FilePath:    "docs/commands/config.md",
			Context:     string(ContextCommand),
			Priority:    7,
			Description: "Manage DevEx configuration",
		},
		{
			ID:          "templates",
			Title:       "Template System",
			Category:    "Configuration",
			Keywords:    []string{"templates", "preset", "team"},
			FilePath:    "docs/templates.md",
			Context:     string(ContextConfiguration),
			Priority:    8,
			Description: "Using and creating DevEx templates",
		},
		{
			ID:          "troubleshooting",
			Title:       "Troubleshooting",
			Category:    "Help",
			Keywords:    []string{"troubleshoot", "error", "problem", "issue"},
			FilePath:    "docs/troubleshooting.md",
			Context:     string(ContextTroubleshooting),
			Priority:    9,
			Description: "Common issues and their solutions",
		},
		{
			ID:          "recover",
			Title:       "devex recover",
			Category:    "Commands",
			Keywords:    []string{"recover", "recovery", "error", "fix", "troubleshoot"},
			FilePath:    "docs/commands/recover.md",
			Context:     string(ContextCommand),
			Priority:    8,
			Description: "Error recovery and troubleshooting assistance",
		},
		{
			ID:          "faq",
			Title:       "Frequently Asked Questions",
			Category:    "Help",
			Keywords:    []string{"faq", "questions", "answers"},
			FilePath:    "docs/faq.md",
			Context:     string(ContextTroubleshooting),
			Priority:    10,
			Description: "Answers to common questions",
		},
	}

	for _, topic := range topics {
		hm.topics[topic.ID] = topic
	}

	return nil
}

// GetContextualHelp provides help based on current context
func (hm *HelpManager) GetContextualHelp(context HelpContext, specific string) (string, error) {
	topic, err := hm.contextualTopic(context, specific)
	if err != nil {
		return "", err
	}
	return hm.RenderTopic(topic.ID)
}

// contextualTopic finds the topic that matches specific, or else the most
// important topic of the context.
func (hm *HelpManager) contextualTopic(context HelpContext, specific string) (*HelpTopic, error) {
	topics := hm.GetTopicsByContext(context)

	if specific != "" {
		// Look for specific topic within context
		for _, topic := range topics {
			if strings.Contains(strings.ToLower(topic.Title), strings.ToLower(specific)) ||
				contains(topic.Keywords, strings.ToLower(specific)) {
				return topic, nil
			}
		}
	}

	if len(topics) > 0 {
		// Return the highest priority topic for this context
		return topics[0], nil
	}

	return nil, fmt.Errorf("no help found for context '%s'", context)
}

// contains checks if a slice contains a string
func contains(slice []string, item string) bool {
	for _, s := range slice {
		if strings.Contains(strings.ToLower(s), item) {
			return true
		}
	}
	return false
}
