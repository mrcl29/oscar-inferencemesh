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
	reloaded, err := LoadOrCreateFileConfig(configPath)
	if err != nil {
		t.Fatalf("failed to reload config: %v", err)
	}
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

func TestSaveClusterFormPreservesFieldsAndHandlesRename(t *testing.T) {
	cfg := DefaultFileConfig()
	cfg.CurrentCluster = "primary"
	cfg.Defaults.FederatedClusters = []string{"primary", "other"}
	cfg.Clusters = map[string]ClusterConfig{
		"primary": {
			Endpoint:        "https://old.example",
			AuthUser:        "user",
			AuthPassword:    "pass",
			AuthToken:       "preserve-token",
			SSLVerify:       true,
			KubeAPIServer:   "https://k8s.example:6443",
			KubeContext:     "ctx-a",
			KubeconfigPath:  "/etc/kube/a.yaml",
			KubeToken:       "kube-tok",
			KubeTokenFile:   "/var/secrets/tok",
			KubeCAFile:      "/var/secrets/ca.crt",
			Namespace:       "custom-ns",
			RoutableAddress: "203.0.113.5",
			RoutablePort:    8443,
		},
		"other": {Endpoint: "https://other.example"},
	}
	m := newMenuModel(cfg, filepath.Join(t.TempDir(), "config.yaml"))
	m.initClusterForm("primary", cfg.Clusters["primary"])
	m.state = stateClusterForm

	// Collision rename must fail and stay on form.
	m.formInputs[0].SetValue("other")
	res, _ := m.saveClusterForm()
	m = res.(*menuModel)
	if m.state != stateClusterForm || m.noticeType != "error" {
		t.Fatalf("expected rename collision to stay on form with error, got state=%d notice=%q", m.state, m.notice)
	}
	if _, ok := m.cfg.Clusters["primary"]; !ok {
		t.Fatal("primary cluster must not be deleted on failed rename")
	}

	// Valid rename updates CurrentCluster, FederatedClusters, and preserves untouched fields.
	m.formInputs[0].SetValue("primary-renamed")
	m.formInputs[1].SetValue("https://new.example")
	res, _ = m.saveClusterForm()
	m = res.(*menuModel)
	if m.state != stateMainMenu {
		t.Fatalf("expected return to main menu after valid rename, got state=%d notice=%q", m.state, m.notice)
	}
	got, ok := m.cfg.Clusters["primary-renamed"]
	if !ok {
		t.Fatal("expected renamed cluster to exist")
	}
	if got.AuthToken != "preserve-token" ||
		got.KubeAPIServer != "https://k8s.example:6443" ||
		got.KubeContext != "ctx-a" ||
		got.KubeconfigPath != "/etc/kube/a.yaml" ||
		got.KubeToken != "kube-tok" ||
		got.KubeTokenFile != "/var/secrets/tok" ||
		got.KubeCAFile != "/var/secrets/ca.crt" ||
		got.Namespace != "custom-ns" ||
		got.RoutableAddress != "203.0.113.5" ||
		got.RoutablePort != 8443 {
		t.Fatalf("edit did not preserve untouched ClusterConfig fields: %+v", got)
	}
	if m.cfg.CurrentCluster != "primary-renamed" {
		t.Fatalf("CurrentCluster = %q, want primary-renamed", m.cfg.CurrentCluster)
	}
	if strings.Join(m.cfg.Defaults.FederatedClusters, ",") != "primary-renamed,other" {
		t.Fatalf("FederatedClusters = %v, want [primary-renamed other]", m.cfg.Defaults.FederatedClusters)
	}
}

func TestConfirmDeleteClusterDeterministicAndPrunesFederated(t *testing.T) {
	cfg := DefaultFileConfig()
	cfg.CurrentCluster = "beta"
	cfg.Defaults.FederatedClusters = []string{"alpha", "beta", "zeta"}
	cfg.Clusters = map[string]ClusterConfig{
		"zeta":  {Endpoint: "https://zeta.example"},
		"beta":  {Endpoint: "https://beta.example"},
		"alpha": {Endpoint: "https://alpha.example"},
	}
	m := newMenuModel(cfg, filepath.Join(t.TempDir(), "config.yaml"))
	m.targetClusterName = "beta"
	m.state = stateConfirmDeleteCluster

	res, _ := m.updateConfirmDeleteCluster(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = res.(*menuModel)
	if m.cfg.CurrentCluster != "alpha" {
		t.Fatalf("CurrentCluster after deleting active = %q, want alpha", m.cfg.CurrentCluster)
	}
	if strings.Join(m.cfg.Defaults.FederatedClusters, ",") != "alpha,zeta" {
		t.Fatalf("FederatedClusters = %v, want [alpha zeta]", m.cfg.Defaults.FederatedClusters)
	}
}

func TestSetConfigKeyValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := DefaultFileConfig()
	cfg.Defaults.WaitingQueueDownscaleThresh = intPtr(2)
	cfg.Defaults.WaitingQueueUpscaleThresh = intPtr(5)
	var out bytes.Buffer

	if err := setConfigKey(cfg, path, "model", "  my-model  ", &out); err != nil {
		t.Fatalf("set model failed: %v", err)
	}
	if cfg.Defaults.Model != "my-model" {
		t.Fatalf("Model = %q, want trimmed 'my-model'", cfg.Defaults.Model)
	}
	if err := setConfigKey(cfg, path, "namespace", "  custom-ns  ", &out); err != nil {
		t.Fatalf("set namespace failed: %v", err)
	}
	if cfg.Defaults.Namespace != "custom-ns" {
		t.Fatalf("Namespace = %q, want trimmed 'custom-ns'", cfg.Defaults.Namespace)
	}
	if err := setConfigKey(cfg, path, "http_port", "9002", &out); err == nil {
		t.Fatal("expected http_port == grpc_port to be rejected")
	}
	if err := setConfigKey(cfg, path, "grpc_port", "9091", &out); err == nil {
		t.Fatal("expected grpc_port == http_port to be rejected")
	}
	if err := setConfigKey(cfg, path, "kv_cache_upscale_threshold", "0.30", &out); err == nil {
		t.Fatal("expected kv_cache_upscale_threshold <= downscale to be rejected")
	}
	if err := setConfigKey(cfg, path, "waiting_queue_upscale_threshold", "2", &out); err == nil {
		t.Fatal("expected waiting_queue_upscale_threshold <= downscale to be rejected")
	}
	if err := setConfigKey(cfg, path, "waiting_queue_upscale_threshold", "0", &out); err == nil {
		t.Fatal("expected waiting_queue_upscale_threshold=0 with nonzero downscale to be rejected")
	}
	cfg.Defaults.WaitingQueueDownscaleThresh = intPtr(0)
	if err := setConfigKey(cfg, path, "waiting_queue_upscale_threshold", "0", &out); err != nil {
		t.Fatalf("expected waiting_queue_upscale_threshold=0 with downscale=0 to succeed, got %v", err)
	}
}

func TestUpdateEditDefaultFieldPortValidation(t *testing.T) {
	cfg := DefaultFileConfig()
	m := newMenuModel(cfg, filepath.Join(t.TempDir(), "config.yaml"))
	m.activeField = fieldHTTPPort
	m.state = stateEditDefaultField
	m.fieldInput = textinput.New()

	for _, invalid := range []string{"0", "65536", "9002", "abc"} {
		m.fieldInput.SetValue(invalid)
		res, _ := m.updateEditDefaultField(tea.KeyMsg{Type: tea.KeyEnter})
		m = res.(*menuModel)
		if m.state != stateEditDefaultField || m.noticeType != "error" {
			t.Fatalf("port %q should fail and stay on edit screen, got state=%d notice=%q", invalid, m.state, m.notice)
		}
	}
	if m.cfg.Defaults.HTTPPort != 9091 {
		t.Fatalf("HTTPPort should remain unchanged at 9091, got %d", m.cfg.Defaults.HTTPPort)
	}
}

func TestConfirmExitDoesNotQuitOnSaveError(t *testing.T) {
	dirAsPath := t.TempDir()
	m := newMenuModel(DefaultFileConfig(), dirAsPath)
	m.dirty = true
	m.state = stateConfirmExit
	m.confirmExitIdx = 0

	res, cmd := m.updateConfirmExit(tea.KeyMsg{Type: tea.KeyEnter})
	m = res.(*menuModel)
	if cmd != nil {
		t.Fatal("expected confirmExit NOT to quit when SaveFileConfig fails")
	}
	if m.noticeType != "error" || !strings.Contains(m.notice, "Failed to save") {
		t.Fatalf("expected save error notice, got type=%q notice=%q", m.noticeType, m.notice)
	}
}

func TestRunConfigInteractiveNonFileReaderFallback(t *testing.T) {
	cfg := DefaultFileConfig()
	var out bytes.Buffer
	if err := RunConfigInteractive(cfg, filepath.Join(t.TempDir(), "config.yaml"), strings.NewReader("view\nexit\n"), &out); err != nil {
		t.Fatalf("expected non-file reader fallback to succeed, got %v", err)
	}
	if !strings.Contains(out.String(), "non-interactive mode") || !strings.Contains(out.String(), "current_cluster: local") {
		t.Fatalf("unexpected headless output: %s", out.String())
	}
}

func TestRunHeadlessFallbackSurfacesSaveError(t *testing.T) {
	var out bytes.Buffer
	if err := runHeadlessFallback(DefaultFileConfig(), t.TempDir(), strings.NewReader("save\n"), &out); err == nil {
		t.Fatal("expected runHeadlessFallback to return SaveFileConfig error")
	}
}
