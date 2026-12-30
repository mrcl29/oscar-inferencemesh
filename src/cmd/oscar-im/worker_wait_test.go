package main

import (
	"path/filepath"
	"testing"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
)

func TestPersistWorkerWaitTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("OSCAR_IM_CONFIG", path)
	cfg := config.DefaultFileConfig()
	if err := persistWorkerWaitTimeout(cfg, 12); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.LoadOrCreateFileConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Defaults.WorkerWaitTimeout != 12 {
		t.Fatalf("persisted timeout = %d, want 12", loaded.Defaults.WorkerWaitTimeout)
	}
}

func TestPersistWorkerWaitTimeoutRejectsNonPositive(t *testing.T) {
	if err := persistWorkerWaitTimeout(config.DefaultFileConfig(), 0); err == nil {
		t.Fatal("expected non-positive timeout to be rejected")
	}
}

func TestPersistInitDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("OSCAR_IM_CONFIG", path)
	cfg := config.DefaultFileConfig()

	if err := persistInitDefaults(cfg, 45, 9191, 9102); err != nil {
		t.Fatalf("persistInitDefaults failed: %v", err)
	}
	loaded, err := config.LoadOrCreateFileConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Defaults.WorkerWaitTimeout != 45 || loaded.Defaults.HTTPPort != 9191 || loaded.Defaults.GRPCPort != 9102 {
		t.Fatalf("persisted defaults = (%d, %d, %d), want (45, 9191, 9102)",
			loaded.Defaults.WorkerWaitTimeout, loaded.Defaults.HTTPPort, loaded.Defaults.GRPCPort)
	}

	if err := persistInitDefaults(cfg, 0, 9191, 9102); err == nil {
		t.Fatal("expected non-positive worker wait timeout to fail")
	}
	if err := persistInitDefaults(cfg, 45, 0, 9102); err == nil {
		t.Fatal("expected invalid http port to fail")
	}
	if err := persistInitDefaults(cfg, 45, 9191, 70000); err == nil {
		t.Fatal("expected out-of-range grpc port to fail")
	}
}
