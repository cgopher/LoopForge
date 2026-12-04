package runtime

import (
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

func seedRunnerLarkStore(t *testing.T, storeRoot string, userID int64) string {
	t.Helper()
	shared := filepath.Join(storeRoot, ".lark-auth", itoa64(userID))
	configDir := filepath.Join(shared, ".lark-cli")
	credsDir := filepath.Join(shared, larkLoginStoreRel)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(credsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(`{"apps":[{"appId":"cli_seed"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(credsDir, "cli_seed_ou_a.enc"), []byte("token-v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(credsDir, "master.key"), []byte("master-key-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	return shared
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var digits []byte
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

// A LOOP node runs with a private HOME, so the responsible user's lark-cli
// state has to be staged for it and refreshed tokens written back.
func TestPrepareRunnerLarkLoginStagesNodeAndWritesBack(t *testing.T) {
	storeRoot := t.TempDir()
	workspace := t.TempDir()
	shared := seedRunnerLarkStore(t, storeRoot, 91)

	env, cleanup, err := PrepareRunnerLarkLogin(workspace, workspace, storeRoot, 91, false)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup == nil {
		t.Fatal("staging an authorized user must return a cleanup that writes back")
	}
	configDir := env["LARKSUITE_CLI_CONFIG_DIR"]
	dataDir := env["LARKSUITE_CLI_DATA_DIR"]
	if !strings.HasPrefix(configDir, workspace) || !strings.HasPrefix(dataDir, workspace) {
		t.Fatalf("staged directories must live under the node workspace: %v", env)
	}
	if _, err := os.Stat(filepath.Join(configDir, "config.json")); err != nil {
		t.Fatalf("config was not staged: %v", err)
	}
	stagedToken := filepath.Join(dataDir, "lark-cli", "cli_seed_ou_a.enc")
	if data, err := os.ReadFile(stagedToken); err != nil || string(data) != "token-v1" {
		t.Fatalf("token was not staged: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "lark-cli", larkLoginKeyFileName(goruntime.GOOS))); err != nil {
		t.Fatalf("master key was not staged with the platform's file name: %v", err)
	}
	if got := env["OPENCLAW_HOME"]; got != "" {
		t.Fatalf("agent workspace marker leaked into the node env: %q", got)
	}

	// A refresh inside the node must reach the persistent store.
	if err := os.WriteFile(stagedToken, []byte("token-v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(shared, larkLoginStoreRel, "cli_seed_ou_a.enc")); err != nil || string(data) != "token-v2" {
		t.Fatalf("refreshed token was not written back: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".agentflow", "lark-auth", "91")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged credentials were not removed: %v", err)
	}
}

func TestPrepareRunnerLarkLoginSkipsUnauthorizedUsers(t *testing.T) {
	storeRoot := t.TempDir()
	workspace := t.TempDir()
	seedRunnerLarkStore(t, storeRoot, 91)

	env, cleanup, err := PrepareRunnerLarkLogin(workspace, workspace, storeRoot, 92, false)
	if err != nil {
		t.Fatal(err)
	}
	if env != nil || cleanup != nil {
		t.Fatalf("a user without authorization must not be staged: %v", env)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".agentflow", "lark-auth", "92")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an unauthorized user got a staged directory: %v", err)
	}
}

// A Docker sandbox sees the workspace at /workspace, so staged credentials
// must be addressed with that path rather than the host path.
func TestPrepareRunnerLarkLoginMapsDockerWorkspace(t *testing.T) {
	storeRoot := t.TempDir()
	workspace := t.TempDir()
	seedRunnerLarkStore(t, storeRoot, 93)
	env, cleanup, err := PrepareRunnerLarkLogin(workspace, "/workspace", storeRoot, 93, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cleanup() }()
	if got := env["LARKSUITE_CLI_CONFIG_DIR"]; !strings.HasPrefix(got, "/workspace/.agentflow/lark-auth/93/") {
		t.Fatalf("docker config dir = %q", got)
	}
	if got := env["LARKSUITE_CLI_DATA_DIR"]; !strings.HasPrefix(got, "/workspace/.agentflow/lark-auth/93/") {
		t.Fatalf("docker data dir = %q", got)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".agentflow", "lark-auth", "93", "config", "config.json")); err != nil {
		t.Fatalf("staged files are not on the host workspace: %v", err)
	}
}

func TestDefaultConversationStoreRootHonorsOverrides(t *testing.T) {
	t.Setenv("AGENTFLOW_CONVERSATION_DIR", "")
	t.Setenv("AGENTFLOW_ASSISTANT_SESSION_DIR", "/tmp/sessions")
	if got := DefaultConversationStoreRoot(); got != filepath.Join("/tmp/sessions", "conversations") {
		t.Fatalf("session dir store root = %q", got)
	}
	t.Setenv("AGENTFLOW_CONVERSATION_DIR", "/tmp/conversations")
	if got := DefaultConversationStoreRoot(); got != filepath.Join("/tmp/conversations", "conversations") {
		t.Fatalf("conversation dir store root = %q", got)
	}
}
