# EPP Configuration (`src/internal/config`)

This package loads environment-backed runtime configuration for the Endpoint Picker (EPP) and OSCAR control plane connector.

## Files

| File                                                                                                                      | Type      | Description                                                                                                                                                   |
| :------------------------------------------------------------------------------------------------------------------------ | :-------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| [`settings.go`](settings.go)                           | Go Source | Defines immutable runtime `Settings`, `Settings.Validate()`, `NormalizeInClusterOscarEndpoint()`, secret-safe `json:"-"` OSCAR auth fields (`OSCAR_AUTH_USER`, `OSCAR_AUTH_PASSWORD`, `OSCAR_AUTH_TOKEN`), autoscaler/reconciliation settings (`EPP_AUTOSCALER_MODE`, `EPP_KV_CACHE_DOWNSCALE_THRESHOLD`, `EPP_QUEUE_DOWNSCALE_THRESHOLD`, `EPP_SCALE_UP_COOLDOWN_SEC`, `EPP_SCALE_DOWN_COOLDOWN_SEC`, `EPP_RECONCILE_INTERVAL_SEC`), and 4-tier precedence (Flags > Env > Persistent File > Defaults), including configurable `composite_score` weights (`EPP_WEIGHT_KV`, `EPP_WEIGHT_WAITING`, `EPP_WEIGHT_RUNNING`; defaults `1.0`, `0.5`, `0.1`). |
| [`file_config.go`](file_config.go)                     | Go Source | Persistent YAML configuration manager (`~/.config/oscar-im/config.yaml`) with XDG support, `defaults.weight_kv`/`weight_waiting`/`weight_running`, and automatic `~/.oscar-cli/config.yaml` cluster import. |
| [`interactive_menu.go`](interactive_menu.go)           | Go Source | Full interactive Terminal UI (TUI) powered by Charm (`bubbletea`, `lipgloss`, `bubbles`) with arrow navigation, alternate screen buffer, and CLI subcommands. |
| [`file_config_test.go`](file_config_test.go)           | Go Test   | Unit tests verifying creation, serialization, cluster switching, and `oscar-cli` import. |
| [`interactive_menu_test.go`](interactive_menu_test.go) | Go Test   | Unit tests verifying subcommands (`view`, `path`, `set`, `use`, `help`) and Bubble Tea key event navigation. |
| [`settings_test.go`](settings_test.go)                 | Go Test   | Unit tests verifying `Settings.Validate()`, hierarchical `FromEnv()` overrides, zero-valued YAML fields, and `composite_score` weight bounds. |
| [`worker_wait_test.go`](worker_wait_test.go)           | Go Test   | Unit tests verifying `EPP_WORKER_WAIT_TIMEOUT_SEC` parsing and validation. |
