package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

func TestRunnerVersionIncludesLarkCLIAuth(t *testing.T) {
	runner := domain.Runner{RunnerVersion: Version()}
	if !runner.SupportsLarkCLIAuth() {
		t.Fatalf("runner build version %q lacks lark-cli auth capability", runner.RunnerVersion)
	}
}

func TestLarkCLIAuthRunnerDispatchUsesPublicScopedState(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = whoami ]; then\n  printf '%s\\n' '{\"available\":true,\"identity\":\"user\",\"onBehalfOf\":{\"userName\":\"Runner User\",\"openId\":\"private-open-id\"}}'\n  exit 0\nfi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "lark-cli"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	d := &Daemon{cfg: Config{DefaultWorkspaceRoot: t.TempDir()}}
	response := d.larkCLIAuth(context.Background(), domain.RunnerWorkspaceRequest{LarkCLIAuth: &domain.LarkCLIAuthRequest{
		Action: "test", FlowID: "cloud-flow-test", UserID: 42,
	}})
	if response.Status != 200 {
		t.Fatalf("runner auth dispatch: %+v", response)
	}
	var result runtime.LarkCLIAuthResult
	if err := json.Unmarshal(response.Payload, &result); err != nil {
		t.Fatal(err)
	}
	if !result.Available || result.Identity != "user" || result.UserName != "Runner User" || result.Phase != "connected" {
		t.Fatalf("unexpected runner auth result: %+v", result)
	}
	for _, req := range []*domain.LarkCLIAuthRequest{
		{Action: "test", FlowID: "cloud-flow-test", UserID: 0},
		{Action: "connect", FlowID: "../escape", UserID: 42},
		{Action: "unknown", FlowID: "cloud-flow-test", UserID: 42},
	} {
		response := d.larkCLIAuth(context.Background(), domain.RunnerWorkspaceRequest{LarkCLIAuth: req})
		if response.Status != 400 {
			t.Fatalf("unsafe runner auth request accepted: %+v -> %+v", req, response)
		}
	}
}
