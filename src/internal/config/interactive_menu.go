// Package config provides the interactive console configuration menu and CLI handlers.
package config

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-isatty"
	"gopkg.in/yaml.v3"
)

// Styling definitions powered by Lip Gloss
var (
	headerStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#FFFFFF")).
			Background(lipgloss.Color("#6366F1")).
			Padding(0, 2).
			MarginBottom(1)

	borderBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#6366F1")).
			Padding(0, 1).
			MarginBottom(1)

	metaLabelStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#818CF8"))

	metaValueStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#E2E8F0"))

	activeCursorStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#10B981"))

	selectedItemStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#38BDF8"))

	normalItemStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#94A3B8"))

	successNoticeStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#34D399"))

	errorNoticeStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#F87171"))

	warnNoticeStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#FBBF24"))

	helpStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#64748B")).
			MarginTop(1)
)

// RunConfigCommand handles the `oscar-im config` command line arguments.
// When invoked without arguments, it launches the full interactive terminal menu.
func RunConfigCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) > 0 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		printConfigHelp(out)
		return nil
	}

	path := GetConfigFilePath()
	cfg, err := LoadOrCreateFileConfig(path)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	if len(args) == 0 {
		return RunConfigInteractive(cfg, path, in, out)
	}

	subcommand := args[0]
	switch subcommand {
	case "view", "show", "cat":
		return PrintConfig(cfg, out)

	case "path":
		fmt.Fprintln(out, path)
		return nil

	case "use", "use-cluster":
		if len(args) < 2 {
			return fmt.Errorf("usage: oscar-im config use <cluster-name>")
		}
		clusterName := args[1]
		if _, ok := cfg.Clusters[clusterName]; !ok {
			return fmt.Errorf("cluster '%s' does not exist in configuration", clusterName)
		}
		cfg.CurrentCluster = clusterName
		if err := SaveFileConfig(path, cfg); err != nil {
			return err
		}
		fmt.Fprintf(out, "Switched active cluster to '%s'\n", clusterName)
		return nil

	case "import", "import-oscar":
		oscarPath := GetOscarCLIConfigPath()
		if len(args) > 1 {
			oscarPath = args[1]
		}
		if err := cfg.ImportFromOscarCLI(oscarPath); err != nil {
			return fmt.Errorf("failed to import clusters from %s: %w", oscarPath, err)
		}
		if err := SaveFileConfig(path, cfg); err != nil {
			return err
		}
		fmt.Fprintf(out, "Successfully imported cluster definitions from %s\n", oscarPath)
		return nil

	case "set":
		if len(args) < 3 {
			return fmt.Errorf("usage: oscar-im config set <key> <value>")
		}
		key, val := args[1], args[2]
		return setConfigKey(cfg, path, key, val, out)

	default:
		return fmt.Errorf("unknown config subcommand '%s'. Run 'oscar-im config --help'", subcommand)
	}
}

// printConfigHelp writes usage and subcommand descriptions for `oscar-im config`.
func printConfigHelp(out io.Writer) {
	fmt.Fprintln(out, "Usage: oscar-im config [subcommand]")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "When run with no arguments, launches the interactive configuration menu.")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "Subcommands:")
	fmt.Fprintln(out, "  view, show            Display current configuration YAML")
	fmt.Fprintln(out, "  path                  Show path to active configuration file")
	fmt.Fprintln(out, "  use <cluster-name>    Switch the active OSCAR cluster")
	fmt.Fprintln(out, "  import [path]         Import clusters from ~/.oscar-cli/config.yaml")
	fmt.Fprintln(out, "  set <key> <value>     Update a default property (model, namespace, http_port, grpc_port, worker_wait_timeout_sec, routing_mode, metrics_scrape_timeout_sec, metrics_max_age_sec, kv_cache_upscale_threshold, waiting_queue_upscale_threshold)")
}

// PrintConfig outputs the configuration in formatted YAML.
func PrintConfig(cfg *FileConfig, out io.Writer) error {
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, string(encoded))
	return nil
}

// setConfigKey validates and persists a single supported defaults key via `oscar-im config set`.
func setConfigKey(cfg *FileConfig, path, key, val string, out io.Writer) error {
	switch strings.ToLower(key) {
	case "model":
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return fmt.Errorf("invalid model: must not be empty")
		}
		cfg.Defaults.Model = trimmed
	case "namespace":
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return fmt.Errorf("invalid namespace: must not be empty")
		}
		cfg.Defaults.Namespace = trimmed
	case "http_port":
		p, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("invalid port: %s (must be in 1..65535)", val)
		}
		if p == cfg.Defaults.GRPCPort {
			return fmt.Errorf("invalid http_port: %d must differ from grpc_port (%d)", p, cfg.Defaults.GRPCPort)
		}
		cfg.Defaults.HTTPPort = p
	case "grpc_port":
		p, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("invalid port: %s (must be in 1..65535)", val)
		}
		if p == cfg.Defaults.HTTPPort {
			return fmt.Errorf("invalid grpc_port: %d must differ from http_port (%d)", p, cfg.Defaults.HTTPPort)
		}
		cfg.Defaults.GRPCPort = p
	case "worker_wait_timeout_sec":
		p, err := strconv.Atoi(val)
		if err != nil || p <= 0 {
			return fmt.Errorf("invalid worker wait timeout: %s (must be greater than zero)", val)
		}
		cfg.Defaults.WorkerWaitTimeout = p
	case "routing_mode":
		if !IsValidRoutingMode(val) {
			return fmt.Errorf("invalid routing_mode: %s (want pass_through, composite_score, least_kv_cache, or least_queue_depth)", val)
		}
		cfg.Defaults.RoutingMode = val
	case "metrics_scrape_timeout_sec":
		v, err := strconv.ParseFloat(val, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return fmt.Errorf("invalid metrics_scrape_timeout_sec: %s (must be finite and > 0)", val)
		}
		cfg.Defaults.MetricsScrapeTimeoutSec = v
	case "metrics_max_age_sec":
		v, err := strconv.ParseFloat(val, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return fmt.Errorf("invalid metrics_max_age_sec: %s (must be finite and > 0)", val)
		}
		cfg.Defaults.MetricsMaxAgeSec = v
	case "kv_cache_upscale_threshold":
		v, err := strconv.ParseFloat(val, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 1.0 {
			return fmt.Errorf("invalid kv_cache_upscale_threshold: %s (must be finite in (0, 1])", val)
		}
		effectiveDown := 0.30
		if cfg.Defaults.KVCacheDownscaleThreshold != nil {
			effectiveDown = *cfg.Defaults.KVCacheDownscaleThreshold
		}
		if v <= effectiveDown {
			return fmt.Errorf("invalid kv_cache_upscale_threshold: %v must be greater than kv_cache_downscale_threshold (%v)", v, effectiveDown)
		}
		cfg.Defaults.KVCacheUpscaleThreshold = v
	case "waiting_queue_upscale_threshold":
		v, err := strconv.Atoi(val)
		if err != nil || v < 0 {
			return fmt.Errorf("invalid waiting_queue_upscale_threshold: %s (must be >= 0)", val)
		}
		effectiveDown := 0
		if cfg.Defaults.WaitingQueueDownscaleThresh != nil {
			effectiveDown = *cfg.Defaults.WaitingQueueDownscaleThresh
		}
		if v == 0 {
			if effectiveDown != 0 {
				return fmt.Errorf("invalid waiting_queue_upscale_threshold: cannot set to 0 while waiting_queue_downscale_threshold is %d", effectiveDown)
			}
		} else if v <= effectiveDown {
			return fmt.Errorf("invalid waiting_queue_upscale_threshold: %d must be greater than waiting_queue_downscale_threshold (%d)", v, effectiveDown)
		}
		cfg.Defaults.WaitingQueueUpscaleThresh = intPtr(v)
	case "min_replicas", "max_replicas":
		return fmt.Errorf("%s cannot be configured in oscar-im: OSCAR is the source of truth for service min_scale/max_scale (query with 'oscar-im status')", key)
	default:
		return fmt.Errorf("unsupported config key '%s'. Supported keys: model, namespace, http_port, grpc_port, worker_wait_timeout_sec, routing_mode, metrics_scrape_timeout_sec, metrics_max_age_sec, kv_cache_upscale_threshold, waiting_queue_upscale_threshold", key)
	}

	if err := SaveFileConfig(path, cfg); err != nil {
		return err
	}
	fmt.Fprintf(out, "Updated %s = %s\n", key, val)
	return nil
}

// RunConfigInteractive runs the interactive Bubble Tea menu.
// If input is non-interactive (pipe/headless or non-file reader), falls back gracefully.
func RunConfigInteractive(cfg *FileConfig, path string, in io.Reader, out io.Writer) error {
	// Detect if running in a real interactive terminal
	if f, ok := in.(*os.File); !ok || (!isatty.IsTerminal(f.Fd()) && !isatty.IsCygwinTerminal(f.Fd())) {
		return runHeadlessFallback(cfg, path, in, out)
	}

	model := newMenuModel(cfg, path)
	prog := tea.NewProgram(
		model,
		tea.WithAltScreen(),
		tea.WithInput(in),
		tea.WithOutput(out),
	)

	_, err := prog.Run()
	return err
}

// Fallback for non-interactive pipelines
func runHeadlessFallback(cfg *FileConfig, path string, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	fmt.Fprintln(out, "OSCAR-IM Configuration Manager (non-interactive mode)")
	fmt.Fprintf(out, "Active cluster: %s\n", cfg.CurrentCluster)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "view" {
			if err := PrintConfig(cfg, out); err != nil {
				return err
			}
		} else if line == "save" {
			if err := SaveFileConfig(path, cfg); err != nil {
				return err
			}
		} else if line == "exit" || line == "quit" {
			break
		}
	}
	return scanner.Err()
}

// --- Bubble Tea State Machine ---

// screenState identifies the active screen in the Bubble Tea configuration menu state machine.
type screenState int

const (
	// stateMainMenu displays the top-level navigation menu.
	stateMainMenu screenState = iota
	// stateSwitchCluster lets the user pick the active OSCAR cluster profile.
	stateSwitchCluster
	// stateClusterListForEdit lists existing clusters alongside an option to add a new one.
	stateClusterListForEdit
	// stateClusterForm renders the add/edit form for a single cluster profile.
	stateClusterForm
	// stateDeleteClusterList lists clusters available for deletion.
	stateDeleteClusterList
	// stateConfirmDeleteCluster prompts for confirmation before deleting a cluster.
	stateConfirmDeleteCluster
	// stateEditDefaults lists editable runtime default properties.
	stateEditDefaults
	// stateEditDefaultField renders the single-field text input for a selected default.
	stateEditDefaultField
	// stateShowYAML renders a read-only YAML preview of the in-memory configuration.
	stateShowYAML
	// stateConfirmExit prompts to save, discard, or cancel when exiting with unsaved changes.
	stateConfirmExit
)

// defaultFieldKind identifies which runtime default field is currently being edited.
type defaultFieldKind int

const (
	// fieldModel edits DefaultsConfig.Model.
	fieldModel defaultFieldKind = iota
	// fieldNamespace edits DefaultsConfig.Namespace.
	fieldNamespace
	// fieldHTTPPort edits DefaultsConfig.HTTPPort.
	fieldHTTPPort
	// fieldGRPCPort edits DefaultsConfig.GRPCPort.
	fieldGRPCPort
)

// menuModel holds the Bubble Tea state, cursors, form inputs, and pending notice for the config TUI.
type menuModel struct {
	cfg        *FileConfig
	path       string
	state      screenState
	dirty      bool
	notice     string
	noticeType string // "success", "error", "warn"

	// Main menu state
	mainMenuItems []string
	mainCursor    int

	// Cluster selection & management
	clusterList       []string
	clusterListCursor int
	targetClusterName string

	// Cluster edit form
	formInputs     []textinput.Model
	formSSLVerify  bool
	formFocusIndex int

	// Defaults editor
	defaultsItems   []string
	defaultsCursor  int
	activeField     defaultFieldKind
	fieldInput      textinput.Model
	confirmExitList []string
	confirmExitIdx  int

	width  int
	height int
}

// newMenuModel constructs the initial Bubble Tea menu model bound to cfg and file path.
func newMenuModel(cfg *FileConfig, path string) *menuModel {
	mainItems := []string{
		"Switch active OSCAR cluster",
		"Add or edit an OSCAR cluster",
		"Delete an OSCAR cluster",
		"Edit runtime defaults (model, namespace, ports)",
		"Import clusters from ~/.oscar-cli/config.yaml",
		"View complete configuration (YAML)",
		"Save configuration to disk",
		"Exit",
	}

	exitItems := []string{
		"Save changes and exit",
		"Discard changes and exit",
		"Cancel (return to menu)",
	}

	return &menuModel{
		cfg:             cfg,
		path:            path,
		state:           stateMainMenu,
		mainMenuItems:   mainItems,
		mainCursor:      0,
		confirmExitList: exitItems,
	}
}

// Init implements tea.Model; no startup command is required.
func (m *menuModel) Init() tea.Cmd {
	return nil
}

// Update implements tea.Model, handling window resize events, Ctrl+C exit, and per-screen key routing.
func (m *menuModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC:
			return m, tea.Quit
		}

		switch m.state {
		case stateMainMenu:
			return m.updateMainMenu(msg)
		case stateSwitchCluster:
			return m.updateSwitchCluster(msg)
		case stateClusterListForEdit:
			return m.updateClusterListForEdit(msg)
		case stateClusterForm:
			return m.updateClusterForm(msg)
		case stateDeleteClusterList:
			return m.updateDeleteClusterList(msg)
		case stateConfirmDeleteCluster:
			return m.updateConfirmDeleteCluster(msg)
		case stateEditDefaults:
			return m.updateEditDefaults(msg)
		case stateEditDefaultField:
			return m.updateEditDefaultField(msg)
		case stateShowYAML:
			return m.updateShowYAML(msg)
		case stateConfirmExit:
			return m.updateConfirmExit(msg)
		}
	}

	return m, nil
}

// updateMainMenu handles navigation, quick-save, screen transitions, and exit on the main menu.
func (m *menuModel) updateMainMenu(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.mainCursor > 0 {
			m.mainCursor--
		} else {
			m.mainCursor = len(m.mainMenuItems) - 1
		}
	case "down", "j":
		if m.mainCursor < len(m.mainMenuItems)-1 {
			m.mainCursor++
		} else {
			m.mainCursor = 0
		}
	case "s":
		if err := SaveFileConfig(m.path, m.cfg); err != nil {
			m.notice = fmt.Sprintf("Failed to save: %v", err)
			m.noticeType = "error"
		} else {
			m.notice = fmt.Sprintf("Configuration saved to %s", m.path)
			m.noticeType = "success"
			m.dirty = false
		}
	case "enter":
		m.notice = ""
		switch m.mainCursor {
		case 0: // Switch active cluster
			m.clusterList = m.getSortedClusterNames()
			m.clusterListCursor = 0
			m.state = stateSwitchCluster
		case 1: // Add or edit cluster
			m.clusterList = m.getSortedClusterNames()
			m.clusterListCursor = 0
			m.state = stateClusterListForEdit
		case 2: // Delete cluster
			m.clusterList = m.getSortedClusterNames()
			m.clusterListCursor = 0
			m.state = stateDeleteClusterList
		case 3: // Edit defaults
			m.refreshDefaultsItems()
			m.defaultsCursor = 0
			m.state = stateEditDefaults
		case 4: // Import clusters
			oscarPath := GetOscarCLIConfigPath()
			if err := m.cfg.ImportFromOscarCLI(oscarPath); err != nil {
				m.notice = fmt.Sprintf("Import error: %v", err)
				m.noticeType = "error"
			} else {
				m.notice = fmt.Sprintf("Successfully imported clusters from %s", oscarPath)
				m.noticeType = "success"
				m.dirty = true
			}
		case 5: // View complete YAML
			m.state = stateShowYAML
		case 6: // Save
			if err := SaveFileConfig(m.path, m.cfg); err != nil {
				m.notice = fmt.Sprintf("Failed to save: %v", err)
				m.noticeType = "error"
			} else {
				m.notice = fmt.Sprintf("Configuration successfully saved to %s", m.path)
				m.noticeType = "success"
				m.dirty = false
			}
		case 7: // Exit
			if m.dirty {
				m.confirmExitIdx = 0
				m.state = stateConfirmExit
			} else {
				return m, tea.Quit
			}
		}

	case "q", "esc":
		if m.dirty {
			m.confirmExitIdx = 0
			m.state = stateConfirmExit
		} else {
			return m, tea.Quit
		}
	}
	return m, nil
}

// updateSwitchCluster handles selection of the active OSCAR cluster.
func (m *menuModel) updateSwitchCluster(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	total := len(m.clusterList) + 1 // clusters + [Back]
	switch msg.String() {
	case "up", "k":
		if m.clusterListCursor > 0 {
			m.clusterListCursor--
		} else {
			m.clusterListCursor = total - 1
		}
	case "down", "j":
		if m.clusterListCursor < total-1 {
			m.clusterListCursor++
		} else {
			m.clusterListCursor = 0
		}
	case "enter":
		if m.clusterListCursor == len(m.clusterList) {
			// Back
			m.state = stateMainMenu
			return m, nil
		}
		selected := m.clusterList[m.clusterListCursor]
		m.cfg.CurrentCluster = selected
		m.dirty = true
		m.notice = fmt.Sprintf("Switched active cluster to '%s'", selected)
		m.noticeType = "success"
		m.state = stateMainMenu
	case "esc", "q":
		m.state = stateMainMenu
	}
	return m, nil
}

// updateClusterListForEdit routes selection to editing an existing cluster or creating a new one.
func (m *menuModel) updateClusterListForEdit(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	total := len(m.clusterList) + 2 // clusters + [+ Add New Cluster] + [Back]
	switch msg.String() {
	case "up", "k":
		if m.clusterListCursor > 0 {
			m.clusterListCursor--
		} else {
			m.clusterListCursor = total - 1
		}
	case "down", "j":
		if m.clusterListCursor < total-1 {
			m.clusterListCursor++
		} else {
			m.clusterListCursor = 0
		}
	case "enter":
		if m.clusterListCursor == total-1 {
			// Back
			m.state = stateMainMenu
			return m, nil
		}
		if m.clusterListCursor == len(m.clusterList) {
			// Add new cluster
			m.initClusterForm("", ClusterConfig{Endpoint: "https://localhost.direct", SSLVerify: false})
			m.state = stateClusterForm
			return m, nil
		}
		// Edit selected cluster
		clusterName := m.clusterList[m.clusterListCursor]
		m.initClusterForm(clusterName, m.cfg.Clusters[clusterName])
		m.state = stateClusterForm
	case "esc", "q":
		m.state = stateMainMenu
	}
	return m, nil
}

// initClusterForm initializes text inputs and SSL toggle state for adding or editing a cluster.
func (m *menuModel) initClusterForm(name string, cl ClusterConfig) {
	m.targetClusterName = name
	m.formFocusIndex = 0
	m.formSSLVerify = cl.SSLVerify

	inputs := make([]textinput.Model, 4)
	inputs[0] = textinput.New()
	inputs[0].Placeholder = "local (cluster identifier)"
	inputs[0].SetValue(name)
	inputs[0].Focus()

	inputs[1] = textinput.New()
	inputs[1].Placeholder = "https://localhost.direct"
	inputs[1].SetValue(cl.Endpoint)

	inputs[2] = textinput.New()
	inputs[2].Placeholder = "admin"
	inputs[2].SetValue(cl.AuthUser)

	inputs[3] = textinput.New()
	inputs[3].Placeholder = "password/token"
	inputs[3].EchoMode = textinput.EchoPassword
	inputs[3].EchoCharacter = '•'
	inputs[3].SetValue(cl.AuthPassword)

	m.formInputs = inputs
}

// updateClusterForm handles focus cycling, SSL toggling, saving, canceling, and text input updates.
func (m *menuModel) updateClusterForm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	totalFormElements := 7 // 4 inputs + SSL toggle + Save + Cancel
	switch msg.String() {
	case "tab", "down":
		m.formFocusIndex = (m.formFocusIndex + 1) % totalFormElements
		m.updateFormFocus()
		return m, nil
	case "shift+tab", "up":
		m.formFocusIndex = (m.formFocusIndex - 1 + totalFormElements) % totalFormElements
		m.updateFormFocus()
		return m, nil
	case "ctrl+s":
		return m.saveClusterForm()
	case "enter":
		if m.formFocusIndex == 4 { // SSL Toggle
			m.formSSLVerify = !m.formSSLVerify
			return m, nil
		}
		if m.formFocusIndex == 5 { // Save
			return m.saveClusterForm()
		}
		if m.formFocusIndex == 6 { // Cancel
			m.state = stateMainMenu
			return m, nil
		}
		// Advance to next field on Enter inside text field
		m.formFocusIndex = (m.formFocusIndex + 1) % totalFormElements
		m.updateFormFocus()
		return m, nil
	case " ":
		if m.formFocusIndex == 4 {
			m.formSSLVerify = !m.formSSLVerify
			return m, nil
		}
	case "esc":
		m.state = stateMainMenu
		return m, nil
	}

	// Update text inputs
	if m.formFocusIndex >= 0 && m.formFocusIndex <= 3 {
		var cmd tea.Cmd
		m.formInputs[m.formFocusIndex], cmd = m.formInputs[m.formFocusIndex].Update(msg)
		return m, cmd
	}

	return m, nil
}

// updateFormFocus focuses the active cluster form text input and blurs all others.
func (m *menuModel) updateFormFocus() {
	for i := range m.formInputs {
		if i == m.formFocusIndex {
			m.formInputs[i].Focus()
		} else {
			m.formInputs[i].Blur()
		}
	}
}

// saveClusterForm validates and writes the cluster form fields into m.cfg, handling renames.
func (m *menuModel) saveClusterForm() (tea.Model, tea.Cmd) {
	name := strings.TrimSpace(m.formInputs[0].Value())
	endpoint := strings.TrimSpace(m.formInputs[1].Value())

	if name == "" {
		m.notice = "Cluster name cannot be empty"
		m.noticeType = "error"
		return m, nil
	}
	if endpoint == "" {
		endpoint = "https://localhost.direct"
	}

	isRename := m.targetClusterName != "" && m.targetClusterName != name
	if isRename {
		if _, exists := m.cfg.Clusters[name]; exists {
			m.notice = fmt.Sprintf("Cluster '%s' already exists", name)
			m.noticeType = "error"
			return m, nil
		}
	}

	// Start from the existing profile on edit so untouched fields (AuthToken, Kube*,
	// Namespace, Routable*) are preserved.
	var cl ClusterConfig
	if m.targetClusterName != "" {
		cl = m.cfg.Clusters[m.targetClusterName]
	}
	cl.Endpoint = endpoint
	cl.AuthUser = strings.TrimSpace(m.formInputs[2].Value())
	cl.AuthPassword = strings.TrimSpace(m.formInputs[3].Value())
	cl.SSLVerify = m.formSSLVerify

	// If renamed, remove old and update references.
	if isRename {
		delete(m.cfg.Clusters, m.targetClusterName)
		if m.cfg.CurrentCluster == m.targetClusterName {
			m.cfg.CurrentCluster = name
		}
		for i, fc := range m.cfg.Defaults.FederatedClusters {
			if strings.TrimSpace(fc) == m.targetClusterName {
				m.cfg.Defaults.FederatedClusters[i] = name
			}
		}
	}

	m.cfg.Clusters[name] = cl
	if m.cfg.CurrentCluster == "" {
		m.cfg.CurrentCluster = name
	}

	m.dirty = true
	m.notice = fmt.Sprintf("Cluster '%s' saved successfully", name)
	m.noticeType = "success"
	m.state = stateMainMenu
	return m, nil
}

// updateDeleteClusterList handles selecting a cluster to delete and entering the confirmation prompt.
func (m *menuModel) updateDeleteClusterList(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	total := len(m.clusterList) + 1
	switch msg.String() {
	case "up", "k":
		if m.clusterListCursor > 0 {
			m.clusterListCursor--
		} else {
			m.clusterListCursor = total - 1
		}
	case "down", "j":
		if m.clusterListCursor < total-1 {
			m.clusterListCursor++
		} else {
			m.clusterListCursor = 0
		}
	case "enter":
		if m.clusterListCursor == len(m.clusterList) {
			m.state = stateMainMenu
			return m, nil
		}
		m.targetClusterName = m.clusterList[m.clusterListCursor]
		m.state = stateConfirmDeleteCluster
	case "esc", "q":
		m.state = stateMainMenu
	}
	return m, nil
}

// updateConfirmDeleteCluster removes the target cluster on confirmation and reassigns CurrentCluster if needed.
func (m *menuModel) updateConfirmDeleteCluster(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch strings.ToLower(msg.String()) {
	case "y", "enter":
		delete(m.cfg.Clusters, m.targetClusterName)
		if m.cfg.CurrentCluster == m.targetClusterName {
			m.cfg.CurrentCluster = ""
			names := m.getSortedClusterNames()
			if len(names) > 0 {
				m.cfg.CurrentCluster = names[0]
			}
		}
		if len(m.cfg.Defaults.FederatedClusters) > 0 {
			var remaining []string
			for _, fc := range m.cfg.Defaults.FederatedClusters {
				if strings.TrimSpace(fc) != m.targetClusterName {
					remaining = append(remaining, fc)
				}
			}
			m.cfg.Defaults.FederatedClusters = remaining
		}
		m.dirty = true
		m.notice = fmt.Sprintf("Cluster '%s' deleted", m.targetClusterName)
		m.noticeType = "warn"
		m.state = stateMainMenu
	case "n", "esc", "q":
		m.state = stateMainMenu
	}
	return m, nil
}

// refreshDefaultsItems rebuilds the displayed list of editable runtime default entries.
func (m *menuModel) refreshDefaultsItems() {
	m.defaultsItems = []string{
		fmt.Sprintf("Model Name:            %s", m.cfg.Defaults.Model),
		fmt.Sprintf("Kubernetes Namespace:  %s", m.cfg.Defaults.Namespace),
		fmt.Sprintf("HTTP Verification Port: %d", m.cfg.Defaults.HTTPPort),
		fmt.Sprintf("gRPC ext_proc Port:    %d", m.cfg.Defaults.GRPCPort),
		"< Back to Main Menu",
	}
}

// updateEditDefaults handles selecting a runtime default field to edit.
func (m *menuModel) updateEditDefaults(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	total := len(m.defaultsItems)
	switch msg.String() {
	case "up", "k":
		if m.defaultsCursor > 0 {
			m.defaultsCursor--
		} else {
			m.defaultsCursor = total - 1
		}
	case "down", "j":
		if m.defaultsCursor < total-1 {
			m.defaultsCursor++
		} else {
			m.defaultsCursor = 0
		}
	case "enter":
		switch m.defaultsCursor {
		case 0:
			m.activeField = fieldModel
			m.fieldInput = textinput.New()
			m.fieldInput.Placeholder = "qwen2-5-05b-instruct"
			m.fieldInput.SetValue(m.cfg.Defaults.Model)
			m.fieldInput.Focus()
			m.state = stateEditDefaultField
		case 1:
			m.activeField = fieldNamespace
			m.fieldInput = textinput.New()
			m.fieldInput.Placeholder = "oscar-svc"
			m.fieldInput.SetValue(m.cfg.Defaults.Namespace)
			m.fieldInput.Focus()
			m.state = stateEditDefaultField
		case 2:
			m.activeField = fieldHTTPPort
			m.fieldInput = textinput.New()
			m.fieldInput.Placeholder = "9091"
			m.fieldInput.SetValue(strconv.Itoa(m.cfg.Defaults.HTTPPort))
			m.fieldInput.Focus()
			m.state = stateEditDefaultField
		case 3:
			m.activeField = fieldGRPCPort
			m.fieldInput = textinput.New()
			m.fieldInput.Placeholder = "9002"
			m.fieldInput.SetValue(strconv.Itoa(m.cfg.Defaults.GRPCPort))
			m.fieldInput.Focus()
			m.state = stateEditDefaultField
		case 4:
			m.state = stateMainMenu
		}
	case "esc", "q":
		m.state = stateMainMenu
	}
	return m, nil
}

// updateEditDefaultField applies validated input to the active runtime default field or cancels back.
func (m *menuModel) updateEditDefaultField(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter":
		val := strings.TrimSpace(m.fieldInput.Value())
		switch m.activeField {
		case fieldModel:
			if val != "" {
				m.cfg.Defaults.Model = val
				m.dirty = true
				m.notice = ""
			}
		case fieldNamespace:
			if val != "" {
				m.cfg.Defaults.Namespace = val
				m.dirty = true
				m.notice = ""
			}
		case fieldHTTPPort:
			p, err := strconv.Atoi(val)
			if err != nil || p < 1 || p > 65535 {
				m.notice = fmt.Sprintf("Invalid HTTP port %q: must be in 1..65535", val)
				m.noticeType = "error"
				return m, nil
			}
			if p == m.cfg.Defaults.GRPCPort {
				m.notice = fmt.Sprintf("Invalid HTTP port %d: must differ from gRPC port (%d)", p, m.cfg.Defaults.GRPCPort)
				m.noticeType = "error"
				return m, nil
			}
			m.cfg.Defaults.HTTPPort = p
			m.dirty = true
			m.notice = ""
		case fieldGRPCPort:
			p, err := strconv.Atoi(val)
			if err != nil || p < 1 || p > 65535 {
				m.notice = fmt.Sprintf("Invalid gRPC port %q: must be in 1..65535", val)
				m.noticeType = "error"
				return m, nil
			}
			if p == m.cfg.Defaults.HTTPPort {
				m.notice = fmt.Sprintf("Invalid gRPC port %d: must differ from HTTP port (%d)", p, m.cfg.Defaults.HTTPPort)
				m.noticeType = "error"
				return m, nil
			}
			m.cfg.Defaults.GRPCPort = p
			m.dirty = true
			m.notice = ""
		}
		m.refreshDefaultsItems()
		m.state = stateEditDefaults
		return m, nil
	case "esc":
		m.state = stateEditDefaults
		return m, nil
	}

	var cmd tea.Cmd
	m.fieldInput, cmd = m.fieldInput.Update(msg)
	return m, cmd
}

// updateShowYAML returns to the main menu when dismissing the YAML preview screen.
func (m *menuModel) updateShowYAML(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter", "esc", "q":
		m.state = stateMainMenu
	}
	return m, nil
}

// updateConfirmExit handles save-and-exit, discard-and-exit, or returning to the main menu.
func (m *menuModel) updateConfirmExit(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	total := len(m.confirmExitList)
	switch msg.String() {
	case "up", "k":
		if m.confirmExitIdx > 0 {
			m.confirmExitIdx--
		} else {
			m.confirmExitIdx = total - 1
		}
	case "down", "j":
		if m.confirmExitIdx < total-1 {
			m.confirmExitIdx++
		} else {
			m.confirmExitIdx = 0
		}
	case "enter":
		switch m.confirmExitIdx {
		case 0: // Save and exit
			if err := SaveFileConfig(m.path, m.cfg); err != nil {
				m.notice = fmt.Sprintf("Failed to save: %v", err)
				m.noticeType = "error"
				return m, nil
			}
			m.dirty = false
			return m, tea.Quit
		case 1: // Discard and exit
			return m, tea.Quit
		case 2: // Cancel
			m.state = stateMainMenu
		}
	case "esc":
		m.state = stateMainMenu
	}
	return m, nil
}

// getSortedClusterNames returns all configured cluster keys in deterministic alphabetical order.
func (m *menuModel) getSortedClusterNames() []string {
	var names []string
	for k := range m.cfg.Clusters {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// --- View Rendering ---

// View implements tea.Model, rendering the banner, metadata card, notice line, and active screen.
func (m *menuModel) View() string {
	var b strings.Builder

	// Top banner
	b.WriteString(headerStyle.Render("OSCAR-IM Configuration Manager"))
	b.WriteString("\n")

	// Context metadata card
	activeName, activeCluster, ok := m.cfg.GetActiveCluster()
	endpoint := "none"
	if ok && activeCluster.Endpoint != "" {
		endpoint = activeCluster.Endpoint
	}

	metaCard := fmt.Sprintf(
		"%s %s\n%s %s (%s)\n%s %s  •  %s %s",
		metaLabelStyle.Render("Config File:   "), metaValueStyle.Render(m.path),
		metaLabelStyle.Render("Active Cluster:"), metaValueStyle.Render(activeName), normalItemStyle.Render(endpoint),
		metaLabelStyle.Render("Target Model:  "), metaValueStyle.Render(m.cfg.Defaults.Model),
		metaLabelStyle.Render("Namespace:     "), metaValueStyle.Render(m.cfg.Defaults.Namespace),
	)
	b.WriteString(borderBoxStyle.Render(metaCard))
	b.WriteString("\n")

	// Notice line
	if m.notice != "" {
		switch m.noticeType {
		case "success":
			b.WriteString(successNoticeStyle.Render("[✓] " + m.notice))
		case "error":
			b.WriteString(errorNoticeStyle.Render("[✗] " + m.notice))
		default:
			b.WriteString(warnNoticeStyle.Render("[!] " + m.notice))
		}
		b.WriteString("\n\n")
	} else if m.dirty {
		b.WriteString(warnNoticeStyle.Render("[!] Unsaved changes pending (press 's' or use menu to save)"))
		b.WriteString("\n\n")
	}

	// Body screen
	switch m.state {
	case stateMainMenu:
		b.WriteString(m.renderList(m.mainMenuItems, m.mainCursor))
		b.WriteString(helpStyle.Render("↑/k: up • ↓/j: down • enter: select • s: save • q: exit"))

	case stateSwitchCluster:
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#818CF8")).Render("Select an OSCAR cluster to activate:"))
		b.WriteString("\n\n")
		var items []string
		for _, name := range m.clusterList {
			prefix := "[ ] "
			if name == m.cfg.CurrentCluster {
				prefix = "[✓] "
			}
			cl := m.cfg.Clusters[name]
			items = append(items, fmt.Sprintf("%s%-14s -> %s", prefix, name, cl.Endpoint))
		}
		items = append(items, "< Back to Main Menu")
		b.WriteString(m.renderList(items, m.clusterListCursor))
		b.WriteString(helpStyle.Render("↑/k: up • ↓/j: down • enter: activate • esc: back"))

	case stateClusterListForEdit:
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#818CF8")).Render("Select a cluster to edit or add a new one:"))
		b.WriteString("\n\n")
		var items []string
		for _, name := range m.clusterList {
			cl := m.cfg.Clusters[name]
			items = append(items, fmt.Sprintf("%-16s (%s)", name, cl.Endpoint))
		}
		items = append(items, "[+ Add New Cluster]")
		items = append(items, "< Back to Main Menu")
		b.WriteString(m.renderList(items, m.clusterListCursor))
		b.WriteString(helpStyle.Render("↑/k: up • ↓/j: down • enter: choose • esc: back"))

	case stateClusterForm:
		title := "Add New Cluster"
		if m.targetClusterName != "" {
			title = fmt.Sprintf("Edit Cluster '%s'", m.targetClusterName)
		}
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#818CF8")).Render(title))
		b.WriteString("\n\n")

		labels := []string{
			"Cluster Name / ID:   ",
			"Endpoint URL:        ",
			"Auth Username:       ",
			"Auth Password/Token: ",
		}
		for i := 0; i < 4; i++ {
			cursor := "  "
			if m.formFocusIndex == i {
				cursor = activeCursorStyle.Render("▸ ")
			}
			b.WriteString(fmt.Sprintf("%s%s%s\n", cursor, metaLabelStyle.Render(labels[i]), m.formInputs[i].View()))
		}

		// SSL Verify toggle
		sslCursor := "  "
		if m.formFocusIndex == 4 {
			sslCursor = activeCursorStyle.Render("▸ ")
		}
		sslStatus := normalItemStyle.Render("[ ] disabled")
		if m.formSSLVerify {
			sslStatus = successNoticeStyle.Render("[✓] enabled")
		}
		b.WriteString(fmt.Sprintf("%s%s%s\n\n", sslCursor, metaLabelStyle.Render("SSL Verification:    "), sslStatus))

		// Buttons
		saveCursor := "  "
		if m.formFocusIndex == 5 {
			saveCursor = activeCursorStyle.Render("▸ ")
		}
		cancelCursor := "  "
		if m.formFocusIndex == 6 {
			cancelCursor = activeCursorStyle.Render("▸ ")
		}
		b.WriteString(fmt.Sprintf("%s%s\n", saveCursor, selectedItemStyle.Render("[ Save Cluster ]")))
		b.WriteString(fmt.Sprintf("%s%s\n", cancelCursor, normalItemStyle.Render("[ Cancel ]")))

		b.WriteString(helpStyle.Render("tab/↓: next field • shift-tab/↑: prev field • space: toggle SSL • ctrl+s: save • esc: cancel"))

	case stateDeleteClusterList:
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F87171")).Render("Select a cluster to DELETE:"))
		b.WriteString("\n\n")
		var items []string
		for _, name := range m.clusterList {
			items = append(items, fmt.Sprintf("%-16s (%s)", name, m.cfg.Clusters[name].Endpoint))
		}
		items = append(items, "< Back to Main Menu")
		b.WriteString(m.renderList(items, m.clusterListCursor))
		b.WriteString(helpStyle.Render("↑/k: up • ↓/j: down • enter: delete • esc: cancel"))

	case stateConfirmDeleteCluster:
		b.WriteString(errorNoticeStyle.Render(fmt.Sprintf("Are you sure you want to permanently delete cluster '%s'?", m.targetClusterName)))
		b.WriteString("\n\n")
		b.WriteString(metaValueStyle.Render("Press [y / enter] to confirm, or [n / esc] to cancel."))
		b.WriteString("\n")

	case stateEditDefaults:
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#818CF8")).Render("Edit runtime defaults:"))
		b.WriteString("\n\n")
		b.WriteString(m.renderList(m.defaultsItems, m.defaultsCursor))
		b.WriteString(helpStyle.Render("↑/k: up • ↓/j: down • enter: edit/toggle • esc: back"))

	case stateEditDefaultField:
		title := "Editing runtime default"
		switch m.activeField {
		case fieldModel:
			title = "Enter Target LLM Model Name:"
		case fieldNamespace:
			title = "Enter Target Kubernetes Namespace:"
		case fieldHTTPPort:
			title = "Enter EPP HTTP Verification Port:"
		case fieldGRPCPort:
			title = "Enter EPP gRPC ext_proc Port:"
		}
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#818CF8")).Render(title))
		b.WriteString("\n\n")
		b.WriteString(activeCursorStyle.Render("▸ "))
		b.WriteString(m.fieldInput.View())
		b.WriteString("\n\n")
		b.WriteString(helpStyle.Render("enter: apply • esc: cancel"))

	case stateShowYAML:
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#818CF8")).Render("Configuration YAML Preview:"))
		b.WriteString("\n\n")
		encoded, _ := yaml.Marshal(m.cfg)
		b.WriteString(normalItemStyle.Render(strings.TrimRight(string(encoded), "\n")))
		b.WriteString("\n")
		b.WriteString("\n")
		b.WriteString(helpStyle.Render("enter / esc / q: return to main menu"))

	case stateConfirmExit:
		b.WriteString(warnNoticeStyle.Render("You have unsaved changes. What would you like to do?"))
		b.WriteString("\n\n")
		b.WriteString(m.renderList(m.confirmExitList, m.confirmExitIdx))
		b.WriteString(helpStyle.Render("↑/k: up • ↓/j: down • enter: choose • esc: return"))
	}

	return b.String()
}

// renderList renders a menu list with an active cursor marker at index cursor.
func (m *menuModel) renderList(items []string, cursor int) string {
	var b strings.Builder
	for i, item := range items {
		if i == cursor {
			b.WriteString(activeCursorStyle.Render("▸ "))
			b.WriteString(selectedItemStyle.Render(item))
			b.WriteString("\n")
		} else {
			b.WriteString("  ")
			b.WriteString(normalItemStyle.Render(item))
			b.WriteString("\n")
		}
	}
	b.WriteString("\n")
	return b.String()
}
