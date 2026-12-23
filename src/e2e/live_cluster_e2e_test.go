//go:build e2e

package e2e_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestE2E_LiveClusterSuite runs the full in-cluster FG-02 routing & outage suite
// against the active Kubernetes context when E2E_LIVE_CLUSTER=1 is set.
func TestE2E_LiveClusterSuite(t *testing.T) {
	if os.Getenv("E2E_LIVE_CLUSTER") != "1" {
		t.Skip("skipping live cluster E2E suite (set E2E_LIVE_CLUSTER=1 to run)")
	}

	script := filepath.Join(repoRootDir(t), "scripts", "development", "verify-fg02-e2e.sh")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("live cluster E2E script failed: %v\n%s", err, string(out))
	}
	t.Logf("live cluster E2E output:\n%s", string(out))
}
