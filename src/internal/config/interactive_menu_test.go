package config

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

func TestRunConfigCommandSubcommands(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.yaml")
	t.Setenv("OSCAR_IM_CONFIG", configPath)

	// Create initial file
	cfg := DefaultFileConfig()
	if err := SaveFileConfig(configPath, cfg); err != nil {
		t.Fatalf("failed to create config: %v", err)
	}

	// 1. Help
	var buf bytes.Buffer
	if err := RunConfigCommand([]string{"help"}, nil, &buf); err != nil {
		t.Fatalf("help failed: %v", err)
	}
	if !strings.Contains(buf.String(), "Usage: oscar-im config") {
		t.Fatalf("expected usage output, got: %s", buf.String())
	}

	// 2. Path
	buf.Reset()
	if err := RunConfigCommand([]string{"path"}, nil, &buf); err != nil {
		t.Fatalf("path failed: %v", err)
	}
	if !strings.Contains(buf.String(), configPath) {
		t.Fatalf("expected path %s, got: %s", configPath, buf.String())
	}

	// 3. View
	buf.Reset()
	if err := RunConfigCommand([]string{"view"}, nil, &buf); err != nil {
		t.Fatalf("view failed: %v", err)
	}
	if !strings.Contains(buf.String(), "current_cluster: local") {
		t.Fatalf("expected current_cluster in yaml, got: %s", buf.String())
	}

	// 4. Set model
	buf.Reset()
	if err := RunConfigCommand([]string{"set", "model", "llama-3-8b"}, nil, &buf); err != nil {
		t.Fatalf("set model failed: %v", err)
	}
	reloaded, _ := LoadOrCreateFileConfig(configPath)
	if reloaded.Defaults.Model != "llama-3-8b" {
		t.Fatalf("expected model llama-3-8b, got %s", reloaded.Defaults.Model)
	}

	// 5. Reject removed docker key
	buf.Reset()
	if err := RunConfigCommand([]string{"set", "docker", "true"}, nil, &buf); err == nil {
		t.Fatal("expected unsupported config key error for docker")
	}

	// 6. Use cluster
	buf.Reset()
	if err := RunConfigCommand([]string{"use", "local"}, nil, &buf); err != nil {
		t.Fatalf("use cluster failed: %v", err)
	}
}

func TestMenuModelNavigationAndActions(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.yaml")
	cfg := DefaultFileConfig()
	cfg.Clusters["test-node"] = ClusterConfig{
		Endpoint: "https://test.oscar.es",
	}

	m := newMenuModel(cfg, configPath)

	// 1. Initial state
	if m.state != stateMainMenu {
		t.Fatalf("expected stateMainMenu, got %d", m.state)
	}
	if m.mainCursor != 0 {
		t.Fatalf("expected initial cursor 0, got %d", m.mainCursor)
	}

	// 2. Down navigation
	msgDown := tea.KeyMsg{Type: tea.KeyDown}
	res, _ := m.Update(msgDown)
	m = res.(*menuModel)
	if m.mainCursor != 1 {
		t.Fatalf("expected cursor 1 after Down, got %d", m.mainCursor)
	}

	// 3. Up navigation
	msgUp := tea.KeyMsg{Type: tea.KeyUp}
	res, _ = m.Update(msgUp)
	m = res.(*menuModel)
	if m.mainCursor != 0 {
		t.Fatalf("expected cursor 0 after Up, got %d", m.mainCursor)
	}

	// 4. Enter on Switch Active Cluster (cursor 0)
	msgEnter := tea.KeyMsg{Type: tea.KeyEnter}
	res, _ = m.Update(msgEnter)
	m = res.(*menuModel)
	if m.state != stateSwitchCluster {
		t.Fatalf("expected stateSwitchCluster, got %d", m.state)
	}

	// 5. Select first cluster with Enter
	res, _ = m.Update(msgEnter)
	m = res.(*menuModel)
	if m.state != stateMainMenu {
		t.Fatalf("expected return to stateMainMenu, got %d", m.state)
	}
	if !m.dirty {
		t.Fatalf("expected dirty=true after switching cluster")
	}

	// 6. Save with 's' key
	msgSave := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}}
	res, _ = m.Update(msgSave)
	m = res.(*menuModel)
	if m.dirty {
		t.Fatalf("expected dirty=false after save")
	}

	// 7. Verify file written
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("expected config file to be written: %v", err)
	}

	// 8. View rendering check
	viewStr := m.View()
	if !strings.Contains(viewStr, "OSCAR-IM Configuration Manager") {
		t.Fatalf("expected title in view output, got: %s", viewStr)
	}
	if !strings.Contains(viewStr, "Switch active OSCAR cluster") {
		t.Fatalf("expected menu item in view output, got: %s", viewStr)
	}
}

func TestMenuModelSubmenuFirstOptionAlignment(t *testing.T) {
	ansiCSI := regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	stripANSI := func(s string) string {
		return ansiCSI.ReplaceAllString(s, "")
	}

	baseModel := func() *menuModel {
		cfg := DefaultFileConfig()
		cfg.Clusters["local"] = ClusterConfig{Endpoint: "http://localhost.direct"}
		cfg.Clusters["oscar-local"] = ClusterConfig{Endpoint: "https://localhost"}
		cfg.CurrentCluster = "local"
		m := newMenuModel(cfg, "/tmp/config.yaml")
		return m
	}

	tests := []struct {
		name           string
		setup          func() *menuModel
		lineContains   string
		expectedPrefix string
		checkNoPadLine bool
	}{
		{
			name: "switch_cluster_selected",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateSwitchCluster
				m.clusterList = []string{"local", "oscar-local"}
				m.clusterListCursor = 0
				return m
			},
			lineContains:   "[✓] local",
			expectedPrefix: "▸ [✓] local",
		},
		{
			name: "switch_cluster_unselected",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateSwitchCluster
				m.clusterList = []string{"local", "oscar-local"}
				m.clusterListCursor = 2
				return m
			},
			lineContains:   "[✓] local",
			expectedPrefix: "  [✓] local",
		},
		{
			name: "edit_cluster_list",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateClusterListForEdit
				m.clusterList = []string{"local"}
				m.clusterListCursor = 0
				return m
			},
			lineContains:   "local            (http://localhost.direct)",
			expectedPrefix: "▸ local",
		},
		{
			name: "cluster_form",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateClusterForm
				m.initClusterForm("", ClusterConfig{Endpoint: "https://localhost.direct"})
				return m
			},
			lineContains:   "Cluster Name / ID:",
			expectedPrefix: "▸ Cluster Name / ID:",
		},
		{
			name: "delete_cluster_list",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateDeleteClusterList
				m.clusterList = []string{"local"}
				m.clusterListCursor = 0
				return m
			},
			lineContains:   "local            (http://localhost.direct)",
			expectedPrefix: "▸ local",
		},
		{
			name: "edit_defaults",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateEditDefaults
				m.refreshDefaultsItems()
				m.defaultsCursor = 0
				return m
			},
			lineContains:   "Model Name:",
			expectedPrefix: "▸ Model Name:",
		},
		{
			name: "edit_default_field",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateEditDefaultField
				m.activeField = fieldModel
				m.fieldInput = textinput.New()
				m.fieldInput.SetValue("llama-3-8b")
				return m
			},
			lineContains:   "llama-3-8b",
			expectedPrefix: "▸ ",
		},
		{
			name: "show_yaml",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateShowYAML
				return m
			},
			lineContains:   "current_cluster:",
			expectedPrefix: "current_cluster:",
			checkNoPadLine: true,
		},
		{
			name: "confirm_exit",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateConfirmExit
				m.confirmExitIdx = 0
				return m
			},
			lineContains:   "Save changes and exit",
			expectedPrefix: "▸ Save changes and exit",
		},
		{
			name: "confirm_delete_cluster",
			setup: func() *menuModel {
				m := baseModel()
				m.state = stateConfirmDeleteCluster
				m.targetClusterName = "local"
				return m
			},
			lineContains:   "Press [y / enter]",
			expectedPrefix: "Press [y / enter]",
			checkNoPadLine: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := tt.setup()
			plain := stripANSI(m.View())
			lines := strings.Split(plain, "\n")

			var matched string
			for _, line := range lines {
				if strings.Contains(line, tt.lineContains) {
					matched = line
					break
				}
			}
			if matched == "" {
				t.Fatalf("did not find line containing %q in view:\n%s", tt.lineContains, plain)
			}
			if !strings.HasPrefix(matched, tt.expectedPrefix) {
				t.Fatalf("line %q does not start with %q (leading whitespace shift)", matched, tt.expectedPrefix)
			}
			if tt.checkNoPadLine {
				last := lines[len(lines)-1]
				if len(last) > 0 && strings.TrimSpace(last) == "" {
					t.Fatalf("view ends with space-only padded line: %q", last)
				}
				// Check body lines after the metadata box closing border and before helpStyle MarginTop.
				inBody := false
				for i, line := range lines {
					if strings.HasPrefix(line, "╰") {
						inBody = true
						continue
					}
					if !inBody {
						continue
					}
					// Skip the borderBoxStyle MarginBottom(1) line right after the closing border.
					if i > 0 && strings.HasPrefix(lines[i-1], "╰") {
						continue
					}
					// Stop at helpStyle line (or its MarginTop(1) line right before it).
					if i+1 < len(lines) && strings.Contains(lines[i+1], "return to main menu") {
						break
					}
					if len(line) > 0 && strings.TrimSpace(line) == "" {
						t.Fatalf("body contains unexpected space-only padded line: %q\nfull view:\n%s", line, plain)
					}
				}
			}
		})
	}
}
