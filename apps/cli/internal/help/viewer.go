package help

import (
	"fmt"
	"os"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/list"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
)

const allTopicsTitle = "DevEx Help Topics"

// ViewerState represents the current state of the help viewer
type ViewerState int

const (
	StateTopicList ViewerState = iota
	StateTopicView
	StateSearch
)

// ViewerModel represents the help viewer TUI model
type ViewerModel struct {
	helpManager *HelpManager
	state       ViewerState
	width       int
	height      int

	// Topic list view
	topicList list.Model
	topics    []list.Item

	// Topic content view
	viewport     viewport.Model
	currentTopic *HelpTopic
	content      string

	// Search functionality
	searchInput textinput.Model
	searchQuery string
	searchMode  bool

	// Navigation
	breadcrumbs []string
	keys        KeyMap
}

// TopicItem implements list.Item for help topics
type TopicItem struct {
	topic *HelpTopic
}

func (i TopicItem) FilterValue() string {
	return i.topic.Title + " " + strings.Join(i.topic.Keywords, " ")
}

func (i TopicItem) Title() string       { return i.topic.Title }
func (i TopicItem) Description() string { return i.topic.Description }

// KeyMap defines key bindings for the help viewer
type KeyMap struct {
	Up       key.Binding
	Down     key.Binding
	Left     key.Binding
	Right    key.Binding
	Back     key.Binding
	Enter    key.Binding
	Search   key.Binding
	Help     key.Binding
	Quit     key.Binding
	Escape   key.Binding
	PageUp   key.Binding
	PageDown key.Binding
	Home     key.Binding
	End      key.Binding
}

// DefaultKeyMap returns the default key map
func DefaultKeyMap() KeyMap {
	return KeyMap{
		Up: key.NewBinding(
			key.WithKeys("up", "k"),
			key.WithHelp("↑/k", "move up"),
		),
		Down: key.NewBinding(
			key.WithKeys("down", "j"),
			key.WithHelp("↓/j", "move down"),
		),
		Left: key.NewBinding(
			key.WithKeys("left", "h"),
			key.WithHelp("←/h", "back"),
		),
		Right: key.NewBinding(
			key.WithKeys("right", "l"),
			key.WithHelp("→/l", "select"),
		),
		Back: key.NewBinding(
			key.WithKeys("backspace"),
			key.WithHelp("backspace", "back"),
		),
		Enter: key.NewBinding(
			key.WithKeys("enter"),
			key.WithHelp("enter", "select"),
		),
		Search: key.NewBinding(
			key.WithKeys("/"),
			key.WithHelp("/", "search"),
		),
		Help: key.NewBinding(
			key.WithKeys("?"),
			key.WithHelp("?", "help"),
		),
		Quit: key.NewBinding(
			key.WithKeys("q", "ctrl+c"),
			key.WithHelp("q", "quit"),
		),
		Escape: key.NewBinding(
			key.WithKeys("esc"),
			key.WithHelp("esc", "back/cancel"),
		),
		PageUp: key.NewBinding(
			key.WithKeys("pgup", "ctrl+u"),
			key.WithHelp("pgup", "page up"),
		),
		PageDown: key.NewBinding(
			key.WithKeys("pgdown", "ctrl+d"),
			key.WithHelp("pgdown", "page down"),
		),
		Home: key.NewBinding(
			key.WithKeys("home", "g"),
			key.WithHelp("g", "top"),
		),
		End: key.NewBinding(
			key.WithKeys("end", "G"),
			key.WithHelp("G", "bottom"),
		),
	}
}

// NewViewerModel creates a new help viewer model
func NewViewerModel() (*ViewerModel, error) {
	helpManager, err := NewHelpManager(os.Stdout)
	if err != nil {
		return nil, err
	}

	// Initialize topic list
	topics := helpManager.ListTopics()
	items := make([]list.Item, len(topics))
	for i, topic := range topics {
		items[i] = TopicItem{topic: topic}
	}

	topicList := list.New(items, list.NewDefaultDelegate(), 0, 0)
	topicList.Title = allTopicsTitle
	topicList.SetShowStatusBar(false)
	topicList.SetFilteringEnabled(true)

	// Initialize search input
	searchInput := textinput.New()
	searchInput.Placeholder = "Search help topics..."
	searchInput.CharLimit = 50

	// Initialize viewport
	vp := viewport.New()
	vp.SetHorizontalStep(0) // Left goes back, so nothing could undo a scroll to the right

	model := &ViewerModel{
		helpManager: helpManager,
		state:       StateTopicList,
		topicList:   topicList,
		topics:      items,
		viewport:    vp,
		searchInput: searchInput,
		keys:        DefaultKeyMap(),
		breadcrumbs: []string{"Help"},
	}

	return model, nil
}

// Init initializes the model
func (m ViewerModel) Init() tea.Cmd {
	return tea.RequestBackgroundColor
}

// Update handles messages
func (m ViewerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		// The topic box is 2 columns narrower and 6 rows shorter than the screen.
		// Its border and padding take 4 more of each.
		m.helpManager.SetWidth(msg.Width - 6)

		// Update component sizes
		m.topicList.SetSize(msg.Width-4, msg.Height-6)
		m.viewport.SetWidth(msg.Width - 6)
		m.viewport.SetHeight(msg.Height - 10)
		if m.currentTopic != nil {
			m.renderTopic()
		}
		m.searchInput.SetWidth(msg.Width - 7) // prompt, cursor, padding and border

	case tea.BackgroundColorMsg:
		delegate := list.NewDefaultDelegate()
		delegate.Styles = list.NewDefaultItemStyles(msg.IsDark())
		m.topicList.SetDelegate(delegate)
		m.topicList.Styles = list.DefaultStyles(msg.IsDark())

	case tea.PasteMsg:
		if m.searchMode && m.state == StateSearch {
			m.searchInput, cmd = m.searchInput.Update(msg)
			return m, cmd
		}

	case tea.KeyPressMsg:
		if m.searchMode && m.state == StateSearch {
			switch {
			case key.Matches(msg, m.keys.Escape):
				m.searchMode = false
				m.state = StateTopicList
				m.searchInput.SetValue("")
				return m, nil
			case key.Matches(msg, m.keys.Enter):
				m.searchQuery = m.searchInput.Value()
				if m.searchQuery != "" {
					return m.performSearch()
				}
				m.searchMode = false
				m.state = StateTopicList
				m.showAllTopics()
				return m, nil
			case msg.String() == "ctrl+c":
				return m, tea.Quit
			default:
				interaction.PrepareBackspace(&m.searchInput, msg)
				m.searchInput, cmd = m.searchInput.Update(msg)
				return m, cmd
			}
		}

		switch m.state {
		case StateTopicList:
			switch {
			case key.Matches(msg, m.keys.Quit):
				return m, tea.Quit
			case key.Matches(msg, m.keys.Search):
				m.state = StateSearch
				m.searchMode = true
				m.searchInput.Focus()
				return m, nil
			case key.Matches(msg, m.keys.Escape) && m.searchQuery != "":
				m.showAllTopics()
				return m, nil
			case key.Matches(msg, m.keys.Enter), key.Matches(msg, m.keys.Right):
				if selectedItem := m.topicList.SelectedItem(); selectedItem != nil {
					if topicItem, ok := selectedItem.(TopicItem); ok {
						return m.viewTopic(topicItem.topic)
					}
				}
			default:
				m.topicList, cmd = m.topicList.Update(msg)
				cmds = append(cmds, cmd)
			}

		case StateTopicView:
			switch {
			case key.Matches(msg, m.keys.Quit):
				return m, tea.Quit
			case key.Matches(msg, m.keys.Back), key.Matches(msg, m.keys.Escape), key.Matches(msg, m.keys.Left):
				m.state = StateTopicList
				m.currentTopic = nil
				m.breadcrumbs = m.breadcrumbs[:len(m.breadcrumbs)-1]
				return m, nil
			case key.Matches(msg, m.keys.PageUp):
				m.viewport.ScrollUp(m.viewport.Height() / 2)
			case key.Matches(msg, m.keys.PageDown):
				m.viewport.ScrollDown(m.viewport.Height() / 2)
			case key.Matches(msg, m.keys.Up):
				m.viewport.ScrollUp(1)
			case key.Matches(msg, m.keys.Down):
				m.viewport.ScrollDown(1)
			case key.Matches(msg, m.keys.Home):
				m.viewport.GotoTop()
			case key.Matches(msg, m.keys.End):
				m.viewport.GotoBottom()
			default:
				m.viewport, cmd = m.viewport.Update(msg)
				cmds = append(cmds, cmd)
			}
		}
	}

	return m, tea.Batch(cmds...)
}

// View shows the rendered screen in the terminal's alternate buffer.
func (m ViewerModel) View() tea.View {
	view := tea.NewView(m.render())
	view.AltScreen = true
	return view
}

// render returns the help viewer
func (m ViewerModel) render() string {
	if m.width == 0 {
		return "Loading help..."
	}

	// Style definitions
	titleStyle := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#FAFAFA")).
		Background(lipgloss.Color("#7D56F4")).
		Padding(0, 1)

	breadcrumbStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#626262"))

	searchStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#7D56F4")).
		Padding(0, 1)

	contentStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#626262")).
		Padding(1)

	// Header
	header := titleStyle.Render("DevEx Help System")
	breadcrumb := breadcrumbStyle.Render(strings.Join(m.breadcrumbs, " > "))

	var content string
	var footer string

	switch m.state {
	case StateTopicList:
		content = m.topicList.View()
		footer = m.renderFooter()

	case StateSearch:
		if m.searchMode {
			searchBox := searchStyle.Render(m.searchInput.View())
			content = fmt.Sprintf("Search Help Topics\n\n%s\n\nPress Enter to search, Esc to cancel", searchBox)
		} else {
			// Show search results
			content = m.renderSearchResults()
		}
		footer = "Enter: search • Esc: back • Ctrl+C: quit"

	case StateTopicView:
		if m.content != "" {
			content = contentStyle.Width(m.width - 2).Height(m.height - 6).Render(m.viewport.View())
		} else {
			content = "Loading topic content..."
		}
		footer = m.renderViewerFooter()
	}

	// Combine all parts
	view := fmt.Sprintf("%s\n%s\n\n%s\n\n%s",
		header,
		breadcrumb,
		content,
		footer,
	)

	return view
}

// viewTopic switches to viewing a specific topic
func (m *ViewerModel) viewTopic(topic *HelpTopic) (ViewerModel, tea.Cmd) {
	m.currentTopic = topic
	m.state = StateTopicView
	m.breadcrumbs = append(m.breadcrumbs, topic.Title)

	m.renderTopic()
	m.viewport.GotoTop()

	return *m, nil
}

// renderTopic lays the current topic out for the current width.
func (m *ViewerModel) renderTopic() {
	content, err := m.helpManager.RenderTopic(m.currentTopic.ID)
	if err != nil {
		content = fmt.Sprintf("Error loading topic: %s", err)
	}

	m.content = content
	m.viewport.SetContent(content)
}

// performSearch performs a search and updates the topic list
func (m *ViewerModel) performSearch() (ViewerModel, tea.Cmd) {
	results := m.helpManager.SearchTopics(m.searchQuery)

	items := make([]list.Item, len(results))
	for i, topic := range results {
		items[i] = TopicItem{topic: topic}
	}

	m.topicList.SetItems(items)
	m.topicList.Title = fmt.Sprintf("Search Results for '%s'", m.searchQuery)
	m.state = StateTopicList
	m.searchMode = false
	m.searchInput.SetValue("")

	return *m, nil
}

// showAllTopics replaces the results of a search with the list of every topic.
func (m *ViewerModel) showAllTopics() {
	m.searchQuery = ""
	m.topicList.SetItems(m.topics)
	m.topicList.Title = allTopicsTitle
}

// renderFooter renders the footer for the topic list
func (m ViewerModel) renderFooter() string {
	if m.searchQuery != "" {
		return "Enter: view topic • /: search • Esc: all topics • ?: help • q: quit"
	}
	return "Enter: view topic • /: search • ?: help • q: quit"
}

// renderViewerFooter renders the footer for the topic viewer
func (m ViewerModel) renderViewerFooter() string {
	percentage := fmt.Sprintf("%.0f%%", m.viewport.ScrollPercent()*100)
	return fmt.Sprintf("↑/↓: scroll • PgUp/PgDn: page • g/G: top/bottom • ←/Esc: back • %s", percentage)
}

// renderSearchResults renders search results (currently unused but available for future)
func (m ViewerModel) renderSearchResults() string {
	if m.searchQuery == "" {
		return "Enter a search query above"
	}

	results := m.helpManager.SearchTopics(m.searchQuery)
	if len(results) == 0 {
		return fmt.Sprintf("No results found for '%s'", m.searchQuery)
	}

	var content strings.Builder
	fmt.Fprintf(&content, "Found %d result(s) for '%s':\n\n", len(results), m.searchQuery)

	for i, topic := range results {
		fmt.Fprintf(&content, "%d. %s\n   %s\n\n", i+1, topic.Title, topic.Description)
	}

	return content.String()
}

// ShowHelp shows the help viewer as a standalone TUI
func ShowHelp() error {
	model, err := NewViewerModel()
	if err != nil {
		return err
	}

	p := interaction.NewProgram(model)
	_, err = p.Run()
	return err
}

// ShowHelpTopic shows a specific help topic
func ShowHelpTopic(topicID string) error {
	model, err := NewViewerModel()
	if err != nil {
		return err
	}

	// Find and display the specific topic
	topic, err := model.helpManager.GetTopic(topicID)
	if err != nil {
		return err
	}

	newModel, _ := model.viewTopic(topic)
	model = &newModel

	p := interaction.NewProgram(model)
	_, err = p.Run()
	return err
}

// ShowContextualHelp shows help for a specific context
func ShowContextualHelp(context HelpContext, specific string) error {
	model, err := newContextualViewer(context, specific)
	if err != nil {
		return err
	}

	p := interaction.NewProgram(model)
	_, err = p.Run()
	return err
}

func newContextualViewer(context HelpContext, specific string) (*ViewerModel, error) {
	model, err := NewViewerModel()
	if err != nil {
		return nil, err
	}

	topic, err := model.helpManager.contextualTopic(context, specific)
	if err != nil {
		return nil, err
	}

	model.viewTopic(topic)
	model.breadcrumbs = []string{"Help", string(context)}
	return model, nil
}
