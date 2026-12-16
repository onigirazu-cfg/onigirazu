package execution

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"golang.org/x/term"
)

// ============================================================================
// GLANCE-STYLE TUI - Complete Widget-Based Dashboard
// ============================================================================
//
// This is the single, authoritative implementation of interactive mode using Bubble Tea
// for a beautiful terminal user interface with real-time log visualization, statistics
// panels, and keyboard controls.
//
// Previous implementations have been removed in favor of this comprehensive implementation:
// - InteractiveMode (interactive_mode.go) - simple keyboard-based handler
// - InteractiveModeObserver (interactive_mode_observer.go) - event-based observer pattern
// - TmuxManager (tmux_manager.go) - legacy tmux session management
//
// All interactive mode functionality is now exclusively handled by EnhancedTUIModel.

// ExecutionEvent represents an execution event for the TUI
type ExecutionEvent struct {
	Type      string // "execution_start", "play_start", "task_end", "execution_end", "error"
	PlayName  string
	PlayIndex int
	TaskName  string
	HostName  string
	Message   string
	Timestamp time.Time
	// Task status fields (for task_end events)
	TaskFailed   bool
	TaskChanged  bool
	TaskSkipped  bool
	TaskDuration time.Duration
	// Progress tracking
	TotalTaskCount int // Total tasks in the playbook
	// Result of a finished task (task_end)
	Result *types.TaskResult
	// Success of the whole run (execution_end)
	Success bool
	// Rollout: phase and batch (rollout)
	Phase string
	Batch *types.BatchReport
}

// EnhancedTUIModel - the main Bubble Tea model for glance-style dashboard
type EnhancedTUIModel struct {
	// Basic state
	program *tea.Program
	ctx     context.Context
	cancel  context.CancelFunc
	width   int
	height  int

	// Display state
	mode         DisplayMode // Normal, Verbose, Debug
	activeModal  string      // "", "help", "stats", "confirm"
	scrollOffset int         // lines scrolled up from the newest log line
	logs         []LogEntry  // log lines, oldest first
	maxLogs      int

	// Execution state
	playbookName     string
	playCount        int
	totalTaskCount   int // Total tasks in the playbook (for progress calculation)
	currentPlayIndex int
	currentTaskName  string
	currentHost      string
	startTime        time.Time
	elapsedTime      time.Duration
	status           string // "running", "paused", "stopped", "completed"

	// Statistics
	taskStats map[string]*DetailedTaskStats
	hostStats map[string]*DetailedHostStats
	playStats map[string]*DetailedPlayStats
	metrics   *ExecutionMetrics

	// Control state
	paused      bool
	shouldExit  bool
	gracefulReq bool

	// Filter & Search state (Phase 2)
	filterMode         bool   // Is filter mode active?
	searchMode         bool   // Is search mode active?
	searchQuery        string // Current search query
	filterShowErrors   bool   // Show only ERROR level logs
	filterShowWarnings bool   // Show only WARN level logs
	filterShowTasks    bool   // Show only task-related logs

	// Synchronization
	mutex        sync.RWMutex
	eventChan    chan ExecutionEvent
	stopChan     chan struct{}
	tickerChan   chan time.Time
	readyChan    chan struct{} // Signal when TUI is ready to accept logs
	stopCallback func() error

	// controller pauses and stops the run (engine.RunControl)
	controller RunController
	// confirmAction is what the confirm modal asks: "stop" or "quit"
	confirmAction string
	// results of the finished tasks, for the results browser
	results       []types.TaskResult
	resultsCursor int
	failedOnly    bool
	detailOffset  int
	// timelineCursor is the host selected in the timeline
	timelineCursor int
	// rerunHosts are the failed hosts to run again after the dashboard closes
	rerunHosts []string
	// rollout batches and the phase each one is in
	rollout       []types.BatchReport
	rolloutPhases []string
	closeOnce     sync.Once
	readyOnce     sync.Once
}

// DetailedTaskStats extends basic TaskStats with more info
type DetailedTaskStats struct {
	Name            string
	Success         int
	Failed          int
	Changed         int
	Skipped         int
	LastUpdate      time.Time
	Duration        time.Duration
	AvgDuration     time.Duration
	TotalDuration   time.Duration   // Sum of all executions
	MinDuration     time.Duration   // Fastest execution
	MaxDuration     time.Duration   // Slowest execution
	ExecutionCount  int             // Number of times executed
	IndividualTimes []time.Duration // Track each execution time for speed calculation
}

// DetailedHostStats extends basic HostStats with more info
type DetailedHostStats struct {
	Name          string
	TaskCount     int
	SuccessCount  int
	FailedCount   int
	ChangedCount  int
	SkippedCount  int
	LastTaskTime  time.Time
	TotalDuration time.Duration
	AvgTaskTime   time.Duration
}

// DetailedPlayStats extends basic PlayStats
type DetailedPlayStats struct {
	Name      string
	Index     int
	Total     int
	Completed int
	Failed    int
	Duration  time.Duration
	StartTime time.Time
}

// ExecutionMetrics tracks overall execution speed metrics
type ExecutionMetrics struct {
	TotalTasksExecuted int
	TotalDuration      time.Duration
	AvgTaskSpeed       float64 // tasks per second
	MaxTaskSpeed       float64 // peak speed
	MinTaskSpeed       float64 // lowest speed
	FastestTask        *DetailedTaskStats
	SlowestTask        *DetailedTaskStats
	LastUpdated        time.Time
}

// LogEntry represents a single log line
type LogEntry struct {
	Timestamp time.Time
	Level     string // INFO, WARN, ERROR, DEBUG, TASK_START, TASK_END, etc.
	Message   string
	// Tier is the least detailed mode that shows the line: 0 NORMAL,
	// 1 VERBOSE, 2 DEBUG
	Tier int
}

// NewEnhancedTUIModel creates a new enhanced TUI model
func NewEnhancedTUIModel() *EnhancedTUIModel {
	ctx, cancel := context.WithCancel(context.Background())

	return &EnhancedTUIModel{
		ctx:         ctx,
		cancel:      cancel,
		mode:        DisplayNormal,
		status:      "initializing",
		startTime:   time.Now(),
		maxLogs:     5000,
		taskStats:   make(map[string]*DetailedTaskStats),
		hostStats:   make(map[string]*DetailedHostStats),
		playStats:   make(map[string]*DetailedPlayStats),
		metrics:     &ExecutionMetrics{},
		eventChan:   make(chan ExecutionEvent, 100),
		stopChan:    make(chan struct{}),
		tickerChan:  make(chan time.Time),
		readyChan:   make(chan struct{}),
		activeModal: "",
		shouldExit:  false,
		paused:      false,
		gracefulReq: false,
		filterMode:  false,
		searchMode:  false,
		searchQuery: "",
	}
}

// Start runs the TUI (blocking call)
func (m *EnhancedTUIModel) Start() error {
	// Verify stdin is a terminal
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		m.markClosed()
		return fmt.Errorf("interactive mode requires a terminal")
	}

	// Get initial terminal dimensions
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err == nil {
		m.width = w
		m.height = h
	} else {
		// Default fallback size
		m.width = 120
		m.height = 30
	}

	// Create and run the Bubble Tea program with alt screen
	m.program = tea.NewProgram(m, tea.WithAltScreen())

	// Run the TUI (blocking); however it ends, the run no longer waits for it
	_, err = m.program.Run()
	m.markClosed()
	if err != nil {
		return fmt.Errorf("TUI error: %w", err)
	}
	return nil
}

// Stop closes the TUI
func (m *EnhancedTUIModel) Stop() {
	m.markClosed()
	if m.program != nil {
		m.program.Quit()
	}
}

// markClosed records that the dashboard is gone: events are dropped from
// now on instead of blocking the run
func (m *EnhancedTUIModel) markClosed() {
	m.closeOnce.Do(func() {
		m.mutex.Lock()
		m.shouldExit = true
		m.mutex.Unlock()
		close(m.stopChan)
		if m.cancel != nil {
			m.cancel()
		}
	})
}

// GetLogWriter returns an io.Writer that captures logs into the TUI's log buffer
// This allows the logger to send its output to the TUI instead of stdout
func (m *EnhancedTUIModel) GetLogWriter() io.Writer {
	return &tuiLogWriter{tui: m}
}

// WaitForReady blocks until the TUI is ready to accept logs
// This ensures the alt screen is active before playbook execution starts
func (m *EnhancedTUIModel) WaitForReady(timeout time.Duration) error {
	select {
	case <-m.readyChan:
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("TUI failed to initialize within %v", timeout)
	}
}

// tuiLogWriter implements io.Writer and captures logs for the TUI
type tuiLogWriter struct {
	tui            *EnhancedTUIModel
	incompleteLine string // buffer for incomplete lines from partial writes
	mu             sync.Mutex
}

// Write implements io.Writer
func (w *tuiLogWriter) Write(p []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	// Prepend any incomplete line from previous write
	data := w.incompleteLine + string(p)
	w.incompleteLine = ""

	// Process complete lines
	lines := strings.Split(data, "\n")

	// The last element is either empty (if data ends with \n) or incomplete line
	// All other elements are complete lines
	for i := 0; i < len(lines)-1; i++ {
		line := lines[i]
		if line != "" {
			w.tui.AddLog(line)
		}
	}

	// Keep the last element as incomplete line for next write
	if len(lines) > 0 {
		w.incompleteLine = lines[len(lines)-1]
	}

	return len(p), nil
}

// AddLog adds a line of the logger to the log: its level decides the
// modes that show it (warnings and errors always, info in VERBOSE, debug in
// DEBUG)
func (m *EnhancedTUIModel) AddLog(message string) {
	level, text := parseLogLine(logger.Scrub(message))
	tier := 1
	switch level {
	case "ERROR", "WARN":
		tier = 0
	case "DEBUG":
		tier = 2
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.addLog(LogEntry{Timestamp: time.Now(), Level: level, Message: text, Tier: tier})
}

// Init initializes the model (Bubble Tea interface)
func (m *EnhancedTUIModel) Init() tea.Cmd {
	// Signal that the TUI is ready to accept logs; closing the channel
	// reaches a waiter that comes later too
	m.readyOnce.Do(func() { close(m.readyChan) })

	return tea.Batch(
		m.listenForEvents(),
		m.listenForTicks(),
	)
}

// Update processes messages (Bubble Tea interface)
func (m *EnhancedTUIModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, tea.Batch(m.listenForEvents(), m.listenForTicks())

	case tea.KeyMsg:
		_, cmd := m.handleKeypress(msg)
		if cmd != nil {
			return m, tea.Batch(m.listenForEvents(), m.listenForTicks(), cmd)
		}
		return m, tea.Batch(m.listenForEvents(), m.listenForTicks())

	case ExecutionEvent:
		m.processEvent(msg)
		return m, tea.Batch(m.listenForEvents(), m.listenForTicks())

	case tickMsg:
		m.updateElapsedTime()
		return m, tea.Batch(m.listenForEvents(), m.listenForTicks())

	case tea.QuitMsg:
		return m, tea.Quit
	}

	return m, tea.Batch(m.listenForEvents(), m.listenForTicks())
}

// View renders the complete UI (Bubble Tea interface)
func (m *EnhancedTUIModel) View() string {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	// Render based on active modal
	if m.activeModal == "help" {
		return m.renderHelpModal()
	}
	if m.activeModal == "stats" {
		return m.renderStatsModal()
	}
	if m.activeModal == "confirm" {
		return m.renderConfirmModal()
	}
	if m.activeModal == "results" {
		return m.renderResultsModal()
	}
	if m.activeModal == "detail" {
		return m.renderDetailModal()
	}
	if m.activeModal == "timeline" {
		return m.renderTimelineModal()
	}
	if m.activeModal == "rollout" {
		return m.renderRolloutModal()
	}
	if m.activeModal == "hosttimeline" {
		return m.renderHostTimelineModal()
	}

	// Render main dashboard
	return m.renderDashboard()
}

// ============================================================================
// RENDERING FUNCTIONS
// ============================================================================

// renderDashboard renders the main glance-style dashboard
func (m *EnhancedTUIModel) renderDashboard() string {
	if m.width < 80 || m.height < 24 {
		return "Terminal too small. Minimum: 80x24\n"
	}

	// Calculate layout dimensions - CRITICAL: leave room for vertical separator
	borderWidth := 3 // 1 for each border + 1 for separator
	statsWidth := 28 // Fixed width for stats panel content
	logsWidth := m.width - statsWidth - borderWidth
	contentHeight := m.height - 4 // -4 for header and footer

	// Build sections
	header := m.renderHeader()
	logs := m.renderLogsPanel(logsWidth, contentHeight)
	stats := m.renderStatsPanel(statsWidth, contentHeight)
	footer := m.renderFooter()

	// Layout: header / (logs | stats) / footer using proper Lipgloss join
	content := lipgloss.JoinHorizontal(
		lipgloss.Top,
		logs,
		stats,
	)

	return lipgloss.JoinVertical(
		lipgloss.Left,
		header,
		content,
		footer,
	)
}

// renderHeader renders the top header bar with progress
func (m *EnhancedTUIModel) renderHeader() string {
	mode := m.getModeDisplay()
	status := m.getStatusDisplay()

	headerStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color("15")).
		Background(lipgloss.Color("238")).
		Bold(true).
		Padding(0, 1)

	left := fmt.Sprintf("onigirazu - %s", m.playbookName)
	middle := fmt.Sprintf("[%s] %s | ⏱ %s", status, mode, formatDuration(m.elapsedTime))
	right := formatTime(time.Now())

	// Calculate spacing to center
	totalContent := len(left) + len(middle) + len(right) + 4
	if totalContent > m.width {
		return headerStyle.Width(m.width).Render(left + " ... " + status)
	}

	spacing1 := (m.width - len(left) - len(middle)) / 2
	spacing2 := m.width - len(left) - spacing1 - len(middle) - len(right)

	header := left + strings.Repeat(" ", spacing1) + middle + strings.Repeat(" ", spacing2) + right

	headerLine := headerStyle.Width(m.width).Render(header[:m.width])

	// Add progress bar on a second header line if there's space and we have progress data
	_, playTotal := m.getPlayProgress()
	if m.height >= 26 && playTotal > 0 {
		progBarStyle := lipgloss.NewStyle().
			Foreground(lipgloss.Color("242")).
			Padding(0, 1)

		_, failedTasks, _, changedTasks := m.getTaskProgress()
		successTasks, _, _, _ := m.getTaskProgress()

		statusStr := fmt.Sprintf("Tasks: %s%d success %s%d failed %s%d changed",
			lipgloss.NewStyle().Foreground(lipgloss.Color("46")).Render("✓"),
			successTasks,
			lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Render("✗"),
			failedTasks,
			lipgloss.NewStyle().Foreground(lipgloss.Color("226")).Render("⟳"),
			changedTasks,
		)

		progressLine := progBarStyle.Render(statusStr + strings.Repeat(" ", m.width-len(statusStr)-2))
		return headerLine + "\n" + progressLine
	}

	return headerLine
}

// renderLogsPanel renders the scrollable logs section
func (m *EnhancedTUIModel) renderLogsPanel(width int, height int) string {
	panelStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("240")).
		Width(width).
		Height(height).
		Padding(1)

	// Reserve space: border (1) + padding (1) = 2 on each side
	contentWidth := width - 4
	contentHeight := height - 4

	// Absolute safety: ensure contentHeight is at least 1
	if contentHeight < 1 {
		contentHeight = 1
	}

	// Get visible logs
	logs := m.getVisibleLogs(contentHeight)
	logLines := make([]string, 0, contentHeight)

	for _, entry := range logs {
		line := m.formatLogLine(entry, contentWidth)
		// SAFETY: Ensure no line exceeds contentWidth
		if len(line) > contentWidth {
			line = line[:contentWidth]
		}
		logLines = append(logLines, line)
	}

	// Truncate to exact height FIRST (before padding)
	// Always show the most recent logs
	if len(logLines) > contentHeight {
		logLines = logLines[len(logLines)-contentHeight:]
	}

	// Pad to exact height - NO overflow allowed
	for len(logLines) < contentHeight {
		logLines = append(logLines, "")
	}

	// CRITICAL: Join with exactly contentHeight lines
	content := strings.Join(logLines, "\n")

	// Extra safety: verify line count
	lineCount := strings.Count(content, "\n") + 1
	if lineCount > contentHeight {
		// Something went wrong, truncate aggressively
		contentLines := strings.Split(content, "\n")
		if len(contentLines) > contentHeight {
			contentLines = contentLines[len(contentLines)-contentHeight:]
		}
		content = strings.Join(contentLines, "\n")
	}

	return panelStyle.Render(content)
}

// renderStatsPanel renders the statistics panel on the right
func (m *EnhancedTUIModel) renderStatsPanel(width int, height int) string {
	panelStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("240")).
		Width(width).
		Height(height).
		Padding(1)

	// Reserve space: border (1) + padding (1) = 2 on each side
	contentWidth := width - 4
	contentHeight := height - 4

	// Absolute safety: ensure contentHeight is at least 1
	if contentHeight < 1 {
		contentHeight = 1
	}

	var lines []string

	// Title
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("51"))
	lines = append(lines, titleStyle.Render("📊 Statistics"))
	lines = append(lines, "")

	// Play progress with bar
	playCurrent, playTotal := m.getPlayProgress()
	if playTotal > 0 {
		playBar := renderProgressBar(playCurrent, playTotal, contentWidth-3)
		lines = append(lines, "Plays:")
		lines = append(lines, "  "+playBar)
	} else {
		lines = append(lines, "Plays: -/-")
	}

	// Task stats summary with indicators and progress
	successTasks, failedTasks, skippedTasks, changedTasks := m.getTaskProgress()
	completedTasks := successTasks + failedTasks + skippedTasks + changedTasks

	// Use actual total task count if available, otherwise use completed tasks count
	totalTasks := m.totalTaskCount
	if totalTasks == 0 {
		totalTasks = completedTasks
	}

	lines = append(lines, "")
	lines = append(lines, "Tasks:")

	// Task progress bar
	if totalTasks > 0 {
		taskBar := renderProgressBar(successTasks+changedTasks, totalTasks, contentWidth-3)
		lines = append(lines, "  "+taskBar)
	}

	// Task breakdown with indicators
	lines = append(lines, fmt.Sprintf("  %s %d | %s %d", renderTaskStatusIndicator("SUCCESS"), successTasks, renderTaskStatusIndicator("FAILED"), failedTasks))
	lines = append(lines, fmt.Sprintf("  %s %d | %s %d", renderTaskStatusIndicator("CHANGED"), changedTasks, renderTaskStatusIndicator("SKIPPED"), skippedTasks))

	// Hosts, failed ones first
	lines = append(lines, "")
	hostCountStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("45"))
	lines = append(lines, hostCountStyle.Render(fmt.Sprintf("Hosts: %d", len(m.hostStats))))
	lines = append(lines, m.rolloutLines(contentWidth)...)
	lines = append(lines, m.hostLines(contentWidth, contentHeight-len(lines)-8)...)

	// Speed metrics (if there's space)
	if len(lines) < contentHeight-5 {
		lines = append(lines, "")
		speedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("226"))
		avgSpeed, tasksPerSec := m.getSpeedMetrics()
		lines = append(lines, "Speed:")
		lines = append(lines, "  "+speedStyle.Render(avgSpeed))
		lines = append(lines, "  "+speedStyle.Render(tasksPerSec))
	}

	// Current execution info (if there's space)
	if len(lines) < contentHeight-4 && m.currentTaskName != "" {
		lines = append(lines, "")
		lines = append(lines, "Executing:")
		taskStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Italic(true)
		taskName := truncateString(m.currentTaskName, contentWidth-2)
		lines = append(lines, "  "+taskStyle.Render(taskName))

		if len(lines) < contentHeight-2 && m.currentHost != "" {
			hostStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("111"))
			hostName := truncateString(m.currentHost, contentWidth-2)
			lines = append(lines, "  "+hostStyle.Render(hostName))
		}
	}

	// Truncate to exact height FIRST (before padding)
	if len(lines) > contentHeight {
		lines = lines[:contentHeight]
	}

	// Pad to exact height - NEVER overflow
	for len(lines) < contentHeight {
		lines = append(lines, "")
	}

	content := strings.Join(lines, "\n")

	// Extra safety: verify line count
	lineCount := strings.Count(content, "\n") + 1
	if lineCount > contentHeight {
		// Something went wrong, truncate aggressively
		contentLines := strings.Split(content, "\n")
		if len(contentLines) > contentHeight {
			contentLines = contentLines[:contentHeight]
		}
		content = strings.Join(contentLines, "\n")
	}

	return panelStyle.Render(content)
}

// renderFooter renders the bottom footer with key hints
func (m *EnhancedTUIModel) renderFooter() string {
	footerStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color("8")).
		Padding(0, 1)

	hints := []string{"H: Help", "R: Results", "L: Timeline"}
	if len(m.rollout) > 0 {
		hints = append(hints, "B: Rollout")
	}
	hints = append(hints, "F: Filter", "/: Search", "V/D/N: Detail")
	if m.running() {
		hints = append(hints, "P: Pause", "G: Stop")
	}
	if !m.running() && len(m.failedHosts()) > 0 {
		hints = append(hints, "X: Rerun failed")
	}
	hints = append(hints, "Q: Quit")

	if m.paused {
		hints = append([]string{"⏸ PAUSED"}, hints...)
	}
	if m.scrollOffset > 0 {
		hints = append([]string{fmt.Sprintf("↑ %d lines back (End: newest)", m.scrollOffset)}, hints...)
	}

	footer := strings.Join(hints, " │ ")

	// Add filter status if active
	filterStatus := m.getFilterStatus()
	if filterStatus != "" {
		footer = fmt.Sprintf("%s  %s", footer, filterStatus)
	}

	// Add search mode indicator
	if m.searchMode {
		searchPrompt := lipgloss.NewStyle().Foreground(lipgloss.Color("226")).Render(fmt.Sprintf(" / %s_", m.searchQuery))
		footer = fmt.Sprintf("%s%s", footer, searchPrompt)
	}

	return footerStyle.Render(footer)
}

// renderHelpModal renders the help modal overlay
func (m *EnhancedTUIModel) renderHelpModal() string {
	// Create modal content
	helpLines := []string{
		"  KEYBOARD SHORTCUTS",
		"  RUN   P pause/resume · G stop gracefully · Q, Ctrl+C close",
		"        (during a run Q asks, and Y stops the run)",
		"        X after the run: run the failed hosts again",
		"",
		"  VIEW  R task results, Enter details (output, error, diff)",
		"        L timeline per host, Enter its tasks over time",
		"        B rollout batches (health, rollback)",
		"        S statistics · H this help",
		"        ↑↓ j k scroll · PgUp PgDn page · Home End",
		"",
		"  LOG   N results and errors · V + task output and log lines",
		"        D + debug lines",
		"        F filter: E errors, W warnings, T tasks, C clear",
		"        / search (Enter keeps it, Esc leaves)",
	}
	// Pad to minimum height
	for len(helpLines) < 13 {
		helpLines = append(helpLines, "")
	}

	helpText := strings.Join(helpLines, "\n")

	overlayStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("51")).
		Background(lipgloss.Color("16")).
		Foreground(lipgloss.Color("15")).
		Width(66).
		Height(len(helpLines)+2).
		Padding(0, 1)

	// Render overlay
	modal := overlayStyle.Render(helpText)

	// Position modal in center using dashboard as base
	// For now, just overlay on dashboard
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, modal)
}

// renderStatsModal renders the detailed statistics modal
func (m *EnhancedTUIModel) renderStatsModal() string {
	var lines []string
	lines = append(lines, "")
	lines = append(lines, "  DETAILED STATISTICS & SPEED METRICS")
	lines = append(lines, "  ──────────────────────────────────")
	lines = append(lines, "")

	// Speed metrics header
	avgSpeed, tasksPerSec := m.getSpeedMetrics()
	lines = append(lines, "  EXECUTION SPEED:")
	lines = append(lines, fmt.Sprintf("    Avg: %s | Throughput: %s", avgSpeed, tasksPerSec))
	lines = append(lines, "")

	// Fastest and slowest tasks
	fastest, slowest := m.getFastestSlowestTasks()
	if fastest != nil || slowest != nil {
		lines = append(lines, "  PERFORMANCE EXTREMES:")
		if fastest != nil {
			fastName := truncateString(fastest.Name, 35)
			lines = append(lines, fmt.Sprintf("    ⚡ Fastest: %s (%dms)", fastName, fastest.MinDuration.Milliseconds()))
		}
		if slowest != nil {
			slowName := truncateString(slowest.Name, 35)
			lines = append(lines, fmt.Sprintf("    🐢 Slowest: %s (%dms)", slowName, slowest.MaxDuration.Milliseconds()))
		}
		lines = append(lines, "")
	}

	// Task statistics sorted by duration (limit to 6 entries)
	if len(m.taskStats) > 0 {
		lines = append(lines, "  TASKS BY DURATION:")

		// Sort tasks by average duration (slowest first)
		type taskDuration struct {
			name  string
			stats *DetailedTaskStats
		}
		var tasksByDur []taskDuration
		for _, stats := range m.taskStats {
			tasksByDur = append(tasksByDur, taskDuration{stats.Name, stats})
		}
		sort.Slice(tasksByDur, func(i, j int) bool {
			return tasksByDur[i].stats.AvgDuration > tasksByDur[j].stats.AvgDuration
		})

		taskCount := 0
		for _, td := range tasksByDur {
			if taskCount >= 6 {
				break
			}
			taskName := truncateString(td.name, 38)
			taskLine := fmt.Sprintf("    %s (%dms)", taskName, td.stats.AvgDuration.Milliseconds())
			lines = append(lines, taskLine)
			taskCount++
		}
		lines = append(lines, "")
	}

	// Host statistics with timing (limit to 4 entries)
	if len(m.hostStats) > 0 {
		lines = append(lines, "  HOSTS (avg task time):")
		hostCount := 0
		for hostname, stats := range m.hostStats {
			if hostCount >= 4 {
				break
			}
			hostLine := fmt.Sprintf("    %s: %dms", truncateString(hostname, 32), stats.AvgTaskTime.Milliseconds())
			lines = append(lines, hostLine)
			hostCount++
		}
		lines = append(lines, "")
	}

	lines = append(lines, "  Press S or ESC to close")
	lines = append(lines, "")

	// Pad to minimum height
	for len(lines) < 18 {
		lines = append(lines, "")
	}

	statsText := strings.Join(lines, "\n")

	overlayStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("226")).
		Background(lipgloss.Color("16")).
		Foreground(lipgloss.Color("15")).
		Width(65).
		Height(len(lines)+2).
		Padding(0, 1)

	// Render overlay
	modal := overlayStyle.Render(statsText)

	// Position modal below dashboard
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, modal)
}

// renderConfirmModal renders a confirmation modal
func (m *EnhancedTUIModel) renderConfirmModal() string {
	var confirmLines []string
	switch m.confirmAction {
	case "rerun":
		hosts := m.failedHosts()
		list := strings.Join(hosts, ", ")
		if len(list) > 45 {
			list = list[:42] + "..."
		}
		confirmLines = []string{"", "  RUN AGAIN ON FAILED HOSTS", "",
			fmt.Sprintf("  Run the playbook again on %d host(s):", len(hosts)),
			"  " + list, "",
			"  The dashboard closes; the new run gets its own.", "",
			"  [Y] Run again", "  [N] Cancel", ""}
	case "quit":
		confirmLines = []string{"", "  THE RUN IS STILL GOING", "",
			"  Stop it and close the dashboard?", "",
			"  Running tasks finish, no new task starts.", "",
			"  [Y] Stop and close", "  [N] Keep watching", ""}
	default:
		confirmLines = []string{"", "  STOP THE RUN", "",
			"  Stop gracefully?", "",
			"  Running tasks finish, no new task starts.",
			"  The dashboard stays open.", "",
			"  [Y] Stop", "  [N] Cancel", ""}
	}

	confirmText := strings.Join(confirmLines, "\n")

	overlayStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("226")).
		Background(lipgloss.Color("16")).
		Foreground(lipgloss.Color("15")).
		Width(55).
		Height(len(confirmLines)+2).
		Padding(0, 1)

	// Render overlay
	modal := overlayStyle.Render(confirmText)

	// Position modal below dashboard
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, modal)
}

// ============================================================================
// HELPER RENDERING FUNCTIONS
// ============================================================================

// formatLogLine formats a single log entry for display
func (m *EnhancedTUIModel) formatLogLine(entry LogEntry, maxWidth int) string {
	var prefix string

	switch entry.Level {
	case "ERROR":
		prefix = lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Render("✗")
	case "WARN":
		prefix = lipgloss.NewStyle().Foreground(lipgloss.Color("226")).Render("⚠")
	case "TASK_START":
		prefix = lipgloss.NewStyle().Foreground(lipgloss.Color("51")).Render("▶")
	case "TASK_END":
		prefix = lipgloss.NewStyle().Foreground(lipgloss.Color("46")).Render("✓")
	case "DEBUG":
		prefix = lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Render("◆")
	default:
		prefix = "·"
	}

	timeStr := entry.Timestamp.Format("15:04:05")
	timeStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("8"))

	msg := truncateString(entry.Message, maxWidth-len(timeStr)-3)
	return timeStyle.Render(timeStr) + " " + prefix + " " + msg
}

// visible tells whether a line shows in the current mode and filters
func (m *EnhancedTUIModel) visible(entry LogEntry) bool {
	if entry.Tier > m.modeTier() {
		return false
	}
	if m.filterShowErrors && entry.Level != "ERROR" {
		return false
	}
	if m.filterShowWarnings && entry.Level != "WARN" {
		return false
	}
	if m.filterShowTasks && !strings.HasPrefix(entry.Level, "TASK") {
		return false
	}
	if m.searchQuery != "" && !strings.Contains(strings.ToLower(entry.Message), strings.ToLower(m.searchQuery)) {
		return false
	}
	return true
}

func (m *EnhancedTUIModel) modeTier() int {
	switch m.mode {
	case DisplayVerbose:
		return 1
	case DisplayDebug:
		return 2
	}
	return 0
}

// getVisibleLogs returns up to count lines ending scrollOffset lines above
// the newest one
func (m *EnhancedTUIModel) getVisibleLogs(count int) []LogEntry {
	var shown []LogEntry
	for _, entry := range m.logs {
		if m.visible(entry) {
			shown = append(shown, entry)
		}
	}
	offset := m.scrollOffset
	if maxOffset := len(shown) - count; offset > maxOffset {
		offset = maxOffset
	}
	if offset < 0 {
		offset = 0
	}
	end := len(shown) - offset
	start := end - count
	if start < 0 {
		start = 0
	}
	return shown[start:end]
}

// ============================================================================
// PROGRESS & STATUS RENDERING ENHANCEMENTS
// ============================================================================

// updateMetrics recalculates overall execution metrics
func (m *EnhancedTUIModel) updateMetrics() {
	if m.metrics == nil {
		m.metrics = &ExecutionMetrics{}
	}

	totalTasks := 0
	totalDuration := time.Duration(0)
	var fastest, slowest *DetailedTaskStats

	for _, stats := range m.taskStats {
		totalTasks += stats.ExecutionCount
		totalDuration += stats.TotalDuration

		// Find fastest task
		if fastest == nil || stats.MinDuration < fastest.MinDuration {
			fastest = stats
		}

		// Find slowest task
		if slowest == nil || stats.MaxDuration > slowest.MaxDuration {
			slowest = stats
		}
	}

	m.metrics.TotalTasksExecuted = totalTasks
	m.metrics.TotalDuration = totalDuration
	m.metrics.FastestTask = fastest
	m.metrics.SlowestTask = slowest

	// Calculate speed metrics
	if totalDuration > 0 && totalTasks > 0 {
		seconds := totalDuration.Seconds()
		m.metrics.AvgTaskSpeed = float64(totalTasks) / seconds
	}

	m.metrics.LastUpdated = time.Now()
}

// getSpeedMetrics returns formatted speed information
// NOTE: Must be called while holding m.mutex (either Lock or RLock)
func (m *EnhancedTUIModel) getSpeedMetrics() (avgSpeed, tasksPerSec string) {
	if m.metrics == nil || m.elapsedTime == 0 {
		return "- tasks/min", "- tasks/sec"
	}

	successTasks, failedTasks, skippedTasks, changedTasks := m.getTaskProgress()
	totalCompleted := successTasks + failedTasks + skippedTasks + changedTasks

	if totalCompleted == 0 || m.elapsedTime == 0 {
		return "- tasks/min", "- tasks/sec"
	}

	tasksPerMinute := float64(totalCompleted) / m.elapsedTime.Minutes()
	tasksPerSecond := float64(totalCompleted) / m.elapsedTime.Seconds()

	return fmt.Sprintf("%.1f t/min", tasksPerMinute), fmt.Sprintf("%.2f t/sec", tasksPerSecond)
}

// getFastestSlowestTasks returns the fastest and slowest executing tasks
func (m *EnhancedTUIModel) getFastestSlowestTasks() (fastest, slowest *DetailedTaskStats) {
	if len(m.taskStats) == 0 {
		return nil, nil
	}

	for _, stats := range m.taskStats {
		if fastest == nil || stats.MinDuration < fastest.MinDuration {
			fastest = stats
		}
		if slowest == nil || stats.MaxDuration > slowest.MaxDuration {
			slowest = stats
		}
	}

	return fastest, slowest
}

// renderProgressBar renders a visual progress bar with percentage
func renderProgressBar(current, total, width int) string {
	// Ensure width is valid
	if width < 10 || total <= 0 || current < 0 {
		return ""
	}

	percentage := 0
	if total > 0 {
		percentage = (current * 100) / total
	}

	// Calculate filled bars (account for brackets and percentage text)
	barWidth := width - 10 // Leave room for [, ], space, and percentage
	if barWidth < 5 {
		barWidth = 5
	}

	// Ensure barWidth is never negative
	if barWidth <= 0 {
		return ""
	}

	filled := (barWidth * current) / total
	if current > 0 && filled == 0 {
		filled = 1 // Show at least 1 if current > 0
	}

	// Ensure filled never exceeds barWidth
	if filled > barWidth {
		filled = barWidth
	}

	// Determine color based on percentage
	var barStyle lipgloss.Style
	switch {
	case percentage >= 80:
		barStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("46")) // Bright green
	case percentage >= 50:
		barStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("82")) // Green
	case percentage >= 25:
		barStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("226")) // Yellow
	default:
		barStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("196")) // Red
	}

	empty := barWidth - filled
	if empty < 0 {
		empty = 0
	}

	bar := strings.Repeat("█", filled) + strings.Repeat("░", empty)
	return fmt.Sprintf("[%s] %3d%%", barStyle.Render(bar), percentage)
}

// getPlayProgress returns the current play and total plays with estimated ETA
func (m *EnhancedTUIModel) getPlayProgress() (current, total int) {
	return m.currentPlayIndex, m.playCount
}

// getTaskProgress returns overall task statistics
func (m *EnhancedTUIModel) getTaskProgress() (success, failed, skipped, changed int) {
	for _, stats := range m.taskStats {
		success += stats.Success
		failed += stats.Failed
		skipped += stats.Skipped
		changed += stats.Changed
	}
	return
}

// renderTaskStatusIndicator renders a task status with emoji and color
func renderTaskStatusIndicator(level string) string {
	styles := map[string]lipgloss.Style{
		"SUCCESS":     lipgloss.NewStyle().Foreground(lipgloss.Color("46")),  // Bright green
		"FAILED":      lipgloss.NewStyle().Foreground(lipgloss.Color("196")), // Red
		"SKIPPED":     lipgloss.NewStyle().Foreground(lipgloss.Color("242")), // Gray
		"CHANGED":     lipgloss.NewStyle().Foreground(lipgloss.Color("226")), // Yellow
		"IN_PROGRESS": lipgloss.NewStyle().Foreground(lipgloss.Color("51")),  // Cyan
	}

	indicators := map[string]string{
		"SUCCESS":     "✓",
		"FAILED":      "✗",
		"SKIPPED":     "⊘",
		"CHANGED":     "⟳",
		"IN_PROGRESS": "◉",
	}

	style := styles[level]
	indicator := indicators[level]
	if indicator == "" {
		indicator = "·"
	}

	return style.Render(indicator)
}

// ============================================================================
// FILTERING & SEARCH (Phase 2)
// ============================================================================

// applyFilter is called when a filter changes: the view goes back to the
// newest lines
func (m *EnhancedTUIModel) applyFilter() {
	m.scrollOffset = 0
}

// toggleFilterMode toggles filter mode on/off
func (m *EnhancedTUIModel) toggleFilterMode() {
	m.filterMode = !m.filterMode
	if !m.filterMode {
		m.filterShowErrors = false
		m.filterShowWarnings = false
		m.filterShowTasks = false
		m.searchQuery = ""
		m.applyFilter()
	}
}

// cycleErrorFilter toggles the error filter
func (m *EnhancedTUIModel) cycleErrorFilter() {
	m.filterShowErrors = !m.filterShowErrors
	m.filterShowWarnings = false
	m.filterShowTasks = false
	m.searchQuery = ""
	m.applyFilter()
}

// cycleWarningFilter toggles the warning filter
func (m *EnhancedTUIModel) cycleWarningFilter() {
	m.filterShowWarnings = !m.filterShowWarnings
	m.filterShowErrors = false
	m.filterShowTasks = false
	m.searchQuery = ""
	m.applyFilter()
}

// cycleTaskFilter toggles the task filter
func (m *EnhancedTUIModel) cycleTaskFilter() {
	m.filterShowTasks = !m.filterShowTasks
	m.filterShowErrors = false
	m.filterShowWarnings = false
	m.searchQuery = ""
	m.applyFilter()
}

// startSearchMode enters search mode
func (m *EnhancedTUIModel) startSearchMode() {
	m.searchMode = true
	m.searchQuery = ""
	m.applyFilter()
}

// exitSearchMode exits search mode
func (m *EnhancedTUIModel) exitSearchMode() {
	m.searchMode = false
}

// addSearchChar adds a character to the search query
func (m *EnhancedTUIModel) addSearchChar(ch string) {
	if len(m.searchQuery) < 100 { // Limit search query length
		m.searchQuery += ch
		m.applyFilter()
	}
}

// removeSearchChar removes the last character from search query
func (m *EnhancedTUIModel) removeSearchChar() {
	if len(m.searchQuery) > 0 {
		m.searchQuery = m.searchQuery[:len(m.searchQuery)-1]
		m.applyFilter()
	}
}

// clearFilters clears all filters and search
func (m *EnhancedTUIModel) clearFilters() {
	m.filterMode = false
	m.searchMode = false
	m.searchQuery = ""
	m.filterShowErrors = false
	m.filterShowWarnings = false
	m.filterShowTasks = false
	m.applyFilter()
	m.addLog(LogEntry{
		Timestamp: time.Now(),
		Level:     "INFO",
		Message:   "Filters cleared",
	})
}

// getFilterStatus returns a string describing current filter status
func (m *EnhancedTUIModel) getFilterStatus() string {
	var status []string

	if m.filterShowErrors {
		status = append(status, "ERRORS")
	}
	if m.filterShowWarnings {
		status = append(status, "WARNINGS")
	}
	if m.filterShowTasks {
		status = append(status, "TASKS")
	}
	if m.searchQuery != "" {
		status = append(status, fmt.Sprintf(`SEARCH: "%s"`, m.searchQuery))
	}

	if len(status) == 0 {
		return ""
	}
	return fmt.Sprintf("[%s]", strings.Join(status, " | "))
}

// ============================================================================
// KEYBOARD HANDLING
// ============================================================================

// handleKeypress handles keyboard input
func (m *EnhancedTUIModel) handleKeypress(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// If a modal is active, handle modal-specific keys
	if m.activeModal != "" {
		return m.handleModalKeypress(msg)
	}

	// If search mode is active, handle search input differently
	if m.searchMode {
		return m.handleSearchKeypress(msg)
	}

	// Handle global keys
	// Normalize key input: convert "shift+X" to "x" for case-insensitive handling
	keyStr := strings.ToLower(strings.TrimPrefix(msg.String(), "shift+"))

	switch keyStr {
	case "ctrl+c", "q":
		// while the run goes on, closing the dashboard asks to stop it
		m.mutex.RLock()
		running := m.running()
		m.mutex.RUnlock()
		if running {
			m.askConfirm("quit")
			return m, nil
		}
		m.markClosed()
		return m, tea.Quit

	case "l":
		m.mutex.Lock()
		m.activeModal = "timeline"
		m.mutex.Unlock()

	case "x":
		m.askRerun()

	case "b":
		m.mutex.Lock()
		m.activeModal = "rollout"
		m.detailOffset = 0
		m.mutex.Unlock()

	case "r":
		m.mutex.Lock()
		m.activeModal = "results"
		m.resultsCursor = len(m.shownResults()) - 1
		if m.resultsCursor < 0 {
			m.resultsCursor = 0
		}
		m.mutex.Unlock()

	case "h":
		m.mutex.Lock()
		if m.activeModal == "help" {
			m.activeModal = ""
		} else {
			m.activeModal = "help"
		}
		m.mutex.Unlock()

	case "s":
		m.mutex.Lock()
		if m.activeModal == "stats" {
			m.activeModal = ""
		} else {
			m.activeModal = "stats"
		}
		m.mutex.Unlock()

	case "v":
		m.mutex.Lock()
		if m.mode == DisplayVerbose {
			m.mode = DisplayNormal
		} else {
			m.mode = DisplayVerbose
		}
		m.addLog(LogEntry{
			Timestamp: time.Now(),
			Level:     "INFO",
			Message:   fmt.Sprintf("Mode: %s", m.getModeDisplay()),
		})
		m.mutex.Unlock()

	case "d":
		m.mutex.Lock()
		if m.mode == DisplayDebug {
			m.mode = DisplayNormal
		} else {
			m.mode = DisplayDebug
		}
		m.addLog(LogEntry{
			Timestamp: time.Now(),
			Level:     "INFO",
			Message:   fmt.Sprintf("Mode: %s", m.getModeDisplay()),
		})
		m.mutex.Unlock()

	case "n":
		m.mutex.Lock()
		if m.mode != DisplayNormal {
			m.mode = DisplayNormal
			m.addLog(LogEntry{
				Timestamp: time.Now(),
				Level:     "INFO",
				Message:   "Mode: NORMAL",
			})
		}
		m.mutex.Unlock()

	case "p":
		m.togglePause()

	case "g":
		m.mutex.RLock()
		running := m.running()
		m.mutex.RUnlock()
		if running {
			m.askConfirm("stop")
		}

	case "f":
		m.mutex.Lock()
		m.toggleFilterMode()
		if m.filterMode {
			m.addLog(LogEntry{
				Timestamp: time.Now(),
				Level:     "INFO",
				Message:   "Filter mode ON. Press: E=errors, W=warnings, T=tasks, /=search, C=clear",
			})
		}
		m.mutex.Unlock()

	case "e":
		if m.filterMode {
			m.mutex.Lock()
			m.cycleErrorFilter()
			m.mutex.Unlock()
		}

	case "w":
		if m.filterMode {
			m.mutex.Lock()
			m.cycleWarningFilter()
			m.mutex.Unlock()
		}

	case "t":
		if m.filterMode {
			m.mutex.Lock()
			m.cycleTaskFilter()
			m.mutex.Unlock()
		}

	case "/":
		m.mutex.Lock()
		m.startSearchMode()
		m.mutex.Unlock()

	case "c":
		if m.filterMode || m.searchMode {
			m.mutex.Lock()
			m.clearFilters()
			m.mutex.Unlock()
		}

	case "up", "k":
		m.scroll(1)
	case "down", "j":
		m.scroll(-1)
	case "pgup":
		m.scroll(m.height / 2)
	case "pgdown":
		m.scroll(-m.height / 2)
	case "home":
		m.scroll(1 << 30)
	case "end":
		m.scroll(-(1 << 30))
	}

	return m, nil
}

// handleModalKeypress handles keys while a modal is open
func (m *EnhancedTUIModel) handleModalKeypress(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := strings.ToLower(msg.String())
	m.mutex.RLock()
	modal := m.activeModal
	m.mutex.RUnlock()

	switch modal {
	case "confirm":
		switch key {
		case "y", "enter":
			m.mutex.RLock()
			rerun := m.confirmAction == "rerun"
			m.mutex.RUnlock()
			if rerun {
				cmd := m.confirmRerun()
				return m, cmd
			}
			cmd := m.confirm()
			return m, cmd
		case "n", "esc", "q":
			m.mutex.Lock()
			m.activeModal = ""
			m.confirmAction = ""
			m.mutex.Unlock()
		case "ctrl+c": // a second Ctrl+C while asked: stop and close
			m.mutex.Lock()
			m.confirmAction = "quit"
			m.mutex.Unlock()
			cmd := m.confirm()
			return m, cmd
		}
	case "results":
		m.handleResultsKeypress(key)
	case "detail":
		m.handleDetailKeypress(key)
	case "timeline":
		m.handleTimelineKeypress(key)
	case "rollout":
		m.handleRolloutKeypress(key)
	case "hosttimeline":
		m.handleHostTimelineKeypress(key)
	default: // help, stats
		switch key {
		case "esc", "q", "h", "s", "ctrl+c":
			m.mutex.Lock()
			m.activeModal = ""
			m.mutex.Unlock()
		}
	}
	return m, nil
}

// handleSearchKeypress handles keys while in search mode
func (m *EnhancedTUIModel) handleSearchKeypress(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	switch msg.String() {
	case "esc":
		m.exitSearchMode()
	case "enter":
		// Search confirmed, exit search mode but keep the filter active
		m.exitSearchMode()
	case "backspace":
		m.removeSearchChar()
	case "ctrl+c":
		m.exitSearchMode()
		m.clearFilters()
		m.shouldExit = true
		return m, tea.Quit
	default:
		// Add printable characters to search
		if len(msg.String()) == 1 && msg.Runes[0] >= 32 && msg.Runes[0] < 127 {
			m.addSearchChar(msg.String())
		}
	}

	return m, nil
}

// ============================================================================
// EVENT PROCESSING
// ============================================================================

// addLog appends a log line; the oldest lines go beyond maxLogs. A view
// scrolled back keeps its place
func (m *EnhancedTUIModel) addLog(entry LogEntry) {
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now()
	}
	m.logs = append(m.logs, entry)
	if len(m.logs) > m.maxLogs {
		m.logs = append([]LogEntry(nil), m.logs[len(m.logs)-m.maxLogs:]...)
	}
	if m.scrollOffset > 0 && m.visible(entry) {
		m.scrollOffset++
	}
}

// processEvent processes an execution event
func (m *EnhancedTUIModel) processEvent(event ExecutionEvent) {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	level := "INFO"
	msg := logger.Scrub(event.Message)
	event.PlayName = logger.Scrub(event.PlayName)
	taskKey := event.TaskName
	event.TaskName = logger.Scrub(event.TaskName)

	switch event.Type {
	case "execution_start":
		m.playbookName = event.PlayName
		m.playCount = event.PlayIndex
		m.totalTaskCount = event.TotalTaskCount
		m.status = "running"
		m.startTime = time.Now()
		level = "INFO"
		msg = fmt.Sprintf("Starting playbook: %s", event.PlayName)

	case "play_start":
		m.currentPlayIndex = event.PlayIndex
		level = "INFO"

	case "play_end":
		level = "INFO"

	case "rollout":
		m.processRollout(event.Phase, event.Batch)
		return

	case "execution_end":
		switch {
		case m.gracefulReq:
			m.status = "stopped"
			msg = "■ STOPPED by user: " + msg
			level = "WARN"
		case event.Success:
			m.status = "completed"
		default:
			m.status = "failed"
			level = "ERROR"
		}
		m.paused = false
		m.elapsedTime = time.Since(m.startTime)
		m.addLog(LogEntry{Level: level, Message: msg})
		m.addLog(LogEntry{Level: "INFO", Message: "Run finished: R results, Q quit"})
		return

	case "task_start":
		m.currentTaskName = event.TaskName
		m.currentHost = event.HostName
		m.addLog(LogEntry{Level: "TASK_START", Message: msg, Tier: 1})
		return

	case "task_end":
		if event.Result != nil {
			result := *event.Result
			result.TaskName = logger.Scrub(result.TaskName)
			result.Error = logger.Scrub(result.Error)
			result.Output = logger.ScrubCopy(result.Output)
			m.recordResult(result)
			for _, entry := range resultLines(&result) {
				m.addLog(entry)
			}
		}
		// Update stats with proper status counters
		duration := event.TaskDuration
		if duration < 0 {
			duration = 0
		}

		if stats, exists := m.taskStats[taskKey]; exists {
			// Increment appropriate status counter
			if event.TaskFailed {
				stats.Failed++
			} else if event.TaskChanged {
				stats.Changed++
			} else if event.TaskSkipped {
				stats.Skipped++
			} else {
				stats.Success++
			}
			// Update execution metrics
			stats.ExecutionCount++
			stats.TotalDuration += duration
			stats.AvgDuration = stats.TotalDuration / time.Duration(stats.ExecutionCount)
			stats.IndividualTimes = append(stats.IndividualTimes, duration)
			// Update min/max
			if stats.MinDuration == 0 || duration < stats.MinDuration {
				stats.MinDuration = duration
			}
			if duration > stats.MaxDuration {
				stats.MaxDuration = duration
			}
			stats.LastUpdate = time.Now()
		} else {
			// Create new stats entry with status set
			newStats := &DetailedTaskStats{
				Name:            event.TaskName,
				ExecutionCount:  1,
				TotalDuration:   duration,
				AvgDuration:     duration,
				MinDuration:     duration,
				MaxDuration:     duration,
				IndividualTimes: []time.Duration{duration},
				LastUpdate:      time.Now(),
			}
			// Set initial status count
			if event.TaskFailed {
				newStats.Failed = 1
			} else if event.TaskChanged {
				newStats.Changed = 1
			} else if event.TaskSkipped {
				newStats.Skipped = 1
			} else {
				newStats.Success = 1
			}
			m.taskStats[taskKey] = newStats
		}
		return

	case "error":
		level = "ERROR"

	case "debug":
		if m.mode == DisplayDebug {
			level = "DEBUG"
		} else {
			return // Skip debug messages in non-debug mode
		}
	}

	m.addLog(LogEntry{
		Timestamp: time.Now(),
		Level:     level,
		Message:   msg,
	})
}

// ============================================================================
// BUBBLE TEA MESSAGE TYPES
// ============================================================================

type tickMsg time.Time

// listenForTicks returns a command that listens for ticker updates
func (m *EnhancedTUIModel) listenForTicks() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

// listenForEvents returns a command that listens for execution events
func (m *EnhancedTUIModel) listenForEvents() tea.Cmd {
	return func() tea.Msg {
		select {
		case event := <-m.eventChan:
			return event
		case <-m.ctx.Done():
			return nil
		}
	}
}

// updateElapsedTime updates the elapsed time display
func (m *EnhancedTUIModel) updateElapsedTime() {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	if m.running() && m.status != "initializing" {
		m.elapsedTime = time.Since(m.startTime)
	}
}

// ============================================================================
// UTILITY FUNCTIONS
// ============================================================================

// getModeDisplay returns the display string for current mode
func (m *EnhancedTUIModel) getModeDisplay() string {
	switch m.mode {
	case DisplayVerbose:
		return "VERBOSE"
	case DisplayDebug:
		return "DEBUG"
	default:
		return "NORMAL"
	}
}

// getStatusDisplay returns the display string for current status
func (m *EnhancedTUIModel) getStatusDisplay() string {
	if m.paused && m.running() {
		return "⏸ PAUSED"
	}
	return strings.ToUpper(m.status)
}

// formatDuration formats a duration nicely
func formatDuration(d time.Duration) string {
	h := d / time.Hour
	m := (d % time.Hour) / time.Minute
	s := (d % time.Minute) / time.Second

	if h > 0 {
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// formatTime formats a time nicely
func formatTime(t time.Time) string {
	return t.Format("15:04:05")
}

// truncateString truncates a string to a maximum width
func truncateString(s string, maxWidth int) string {
	if len(s) > maxWidth {
		if maxWidth > 3 {
			return s[:maxWidth-3] + "..."
		}
		return s[:maxWidth]
	}
	return s
}

// ============================================================================
// EXECUTION OBSERVER INTERFACE IMPLEMENTATION
// ============================================================================

// OnExecutionStart is called when execution begins
func (m *EnhancedTUIModel) OnExecutionStart(playbookName string, playCount int, taskCount int) {
	m.send(ExecutionEvent{
		Type:           "execution_start",
		PlayName:       playbookName,
		PlayIndex:      playCount,
		TotalTaskCount: taskCount,
		Message:        fmt.Sprintf("Starting playbook: %s (%d plays, %d tasks)", playbookName, playCount, taskCount),
		Timestamp:      time.Now(),
	})
}

// OnPlayStart is called when a play starts
func (m *EnhancedTUIModel) OnPlayStart(playName string, playIndex int, totalPlays int) {
	m.send(ExecutionEvent{
		Type:      "play_start",
		PlayName:  playName,
		PlayIndex: playIndex,
		Message:   fmt.Sprintf("[%d/%d] Play: %s", playIndex, totalPlays, playName),
		Timestamp: time.Now(),
	})
}

// OnPlayEnd is called when a play ends
func (m *EnhancedTUIModel) OnPlayEnd(playName string, playIndex int, success bool, duration time.Duration) {
	status := "✓"
	if !success {
		status = "✗"
	}
	m.send(ExecutionEvent{
		Type:      "play_end",
		PlayName:  playName,
		PlayIndex: playIndex,
		Message:   fmt.Sprintf("%s Play completed: %s (%v)", status, playName, duration.Round(time.Millisecond)),
		Timestamp: time.Now(),
	})
}

// OnTaskStart is called when a task starts
func (m *EnhancedTUIModel) OnTaskStart(taskName string, hostName string) {
	m.send(ExecutionEvent{
		Type:      "task_start",
		TaskName:  taskName,
		HostName:  hostName,
		Message:   fmt.Sprintf("▶ %s on %s", taskName, hostName),
		Timestamp: time.Now(),
	})
}

// OnTaskEnd is called when a task ends
func (m *EnhancedTUIModel) OnTaskEnd(taskResult *types.TaskResult) {
	if taskResult == nil {
		return
	}

	status := "✓"
	if taskResult.Failed {
		status = "✗"
	} else if taskResult.Changed {
		status = "⟳"
	}
	resultCopy := *taskResult

	m.send(ExecutionEvent{
		Type:         "task_end",
		TaskName:     taskResult.TaskName,
		HostName:     taskResult.Host,
		Message:      fmt.Sprintf("%s %s", status, taskResult.TaskName),
		Timestamp:    time.Now(),
		TaskFailed:   taskResult.Failed,
		TaskChanged:  taskResult.Changed,
		TaskSkipped:  taskResult.Skipped,
		TaskDuration: taskResult.Duration,
		Result:       &resultCopy,
	})

	// Update host stats (task stats are updated through event processing)
	m.mutex.Lock()
	defer m.mutex.Unlock()

	// Track duration
	duration := taskResult.Duration
	if duration < 0 {
		duration = 0
	}

	// Update host stats with timing
	hostStats, exists := m.hostStats[taskResult.Host]
	if !exists {
		hostStats = &DetailedHostStats{Name: taskResult.Host}
		m.hostStats[taskResult.Host] = hostStats
	}
	hostStats.TaskCount++
	hostStats.TotalDuration += duration
	hostStats.AvgTaskTime = hostStats.TotalDuration / time.Duration(hostStats.TaskCount)
	switch {
	case taskResult.Failed && !taskResult.Ignored:
		hostStats.FailedCount++
	case taskResult.Skipped:
		hostStats.SkippedCount++
	case taskResult.Changed:
		hostStats.ChangedCount++
	default:
		hostStats.SuccessCount++
	}
	hostStats.LastTaskTime = time.Now()

	// Update overall metrics
	m.updateMetrics()
}

// OnExecutionEnd is called when execution ends
func (m *EnhancedTUIModel) OnExecutionEnd(result *types.PlaybookResult, duration time.Duration) {
	success := result != nil && !result.Failed
	status := "✓ COMPLETED"
	if !success {
		status = "✗ FAILED"
	}
	m.send(ExecutionEvent{
		Type:      "execution_end",
		Message:   fmt.Sprintf("%s in %v", status, duration.Round(time.Millisecond)),
		Timestamp: time.Now(),
		Success:   success,
	})
}

// OnError is called when an error occurs
func (m *EnhancedTUIModel) OnError(taskName string, hostName string, errMsg string) {
	m.send(ExecutionEvent{
		Type:      "error",
		TaskName:  taskName,
		HostName:  hostName,
		Message:   fmt.Sprintf("ERROR: %s", errMsg),
		Timestamp: time.Now(),
	})
}

// SetStopCallback sets the callback for stop requests
func (m *EnhancedTUIModel) SetStopCallback(callback func() error) {
	m.stopCallback = callback
}

// WaitForExit blocks until the TUI signals exit
func (m *EnhancedTUIModel) WaitForExit() {
	for {
		m.mutex.RLock()
		shouldExit := m.shouldExit
		m.mutex.RUnlock()

		if shouldExit {
			break
		}

		time.Sleep(100 * time.Millisecond)
	}
}

// scroll moves the log view by lines: up (older) when positive, down
// (newer) when negative, within the visible lines
func (m *EnhancedTUIModel) scroll(lines int) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	visible := 0
	for _, entry := range m.logs {
		if m.visible(entry) {
			visible++
		}
	}
	maxOffset := visible - m.logLines()
	if maxOffset < 0 {
		maxOffset = 0
	}
	m.scrollOffset += lines
	if m.scrollOffset > maxOffset {
		m.scrollOffset = maxOffset
	}
	if m.scrollOffset < 0 {
		m.scrollOffset = 0
	}
}

// logLines is the number of log lines the logs panel shows
func (m *EnhancedTUIModel) logLines() int {
	n := m.height - 4 - 4
	if n < 1 {
		n = 1
	}
	return n
}

// send passes an event to the dashboard; once it is closed the event is
// dropped, so the run never waits for a dashboard that is gone
func (m *EnhancedTUIModel) send(event ExecutionEvent) {
	select {
	case m.eventChan <- event:
	case <-m.stopChan:
	}
}

// hostLines lists hosts with their ok / changed / failed counts, failed
// hosts (they have left the run) first, within max lines
func (m *EnhancedTUIModel) hostLines(width, max int) []string {
	if max < 1 {
		return nil
	}
	hosts := make([]*DetailedHostStats, 0, len(m.hostStats))
	for _, h := range m.hostStats {
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool {
		if (hosts[i].FailedCount > 0) != (hosts[j].FailedCount > 0) {
			return hosts[i].FailedCount > 0
		}
		return hosts[i].Name < hosts[j].Name
	})
	var out []string
	for i, h := range hosts {
		if i == max-1 && len(hosts) > max {
			out = append(out, fmt.Sprintf("  … %d more", len(hosts)-i))
			break
		}
		counts := fmt.Sprintf("%d/%d/%d", h.SuccessCount, h.ChangedCount, h.FailedCount)
		name := truncateString(h.Name, width-len(counts)-4)
		line := fmt.Sprintf("  %-*s %s", width-len(counts)-3, name, counts)
		color := lipgloss.Color("46")
		switch {
		case h.FailedCount > 0:
			color = lipgloss.Color("196")
		case h.ChangedCount > 0:
			color = lipgloss.Color("226")
		}
		out = append(out, lipgloss.NewStyle().Foreground(color).Render(line))
	}
	return out
}
