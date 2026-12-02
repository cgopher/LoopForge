package runtime

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestRealDaemonBundledSelection is an opt-in check against a real Docker
// daemon: the selection must reuse the labelled platform image by immutable ID
// without pulling or building. Skipped unless both variables are set.
//
//	AGENTFLOW_TEST_REAL_DOCKER=1 AGENTFLOW_TEST_BUNDLED_IMAGE=<image> go test ./internal/runtime/ -run TestRealDaemonBundledSelection
func TestRealDaemonBundledSelection(t *testing.T) {
	if os.Getenv("AGENTFLOW_TEST_REAL_DOCKER") != "1" {
		t.Skip("set AGENTFLOW_TEST_REAL_DOCKER=1")
	}
	image := strings.TrimSpace(os.Getenv("AGENTFLOW_TEST_BUNDLED_IMAGE"))
	if image == "" {
		t.Skip("set AGENTFLOW_TEST_BUNDLED_IMAGE")
	}
	t.Setenv("AGENTFLOW_BROWSER_IMAGE", "")
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", image)

	out, err := exec.Command("docker", "image", "inspect", "--format", "{{.Id}}", image).Output()
	if err != nil {
		t.Fatalf("image missing: %v", err)
	}
	wantID := strings.TrimSpace(string(out))

	started := time.Now()
	spec, err := ensureBrowserImageSpec(context.Background(), nil)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	if spec.name != image {
		t.Fatalf("name=%q want %q", spec.name, image)
	}
	if spec.id != wantID {
		t.Fatalf("id=%q want %q", spec.id, wantID)
	}
	if spec.entrypoint != BrowserBundledEntrypoint {
		t.Fatalf("entrypoint=%q", spec.entrypoint)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("selection took %s; it likely pulled or built", elapsed)
	}
	t.Logf("selected %s (%s) in %s", spec.name, spec.id, elapsed)
}
