package httpapi

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/runtime"
)

func TestLarkCLIAuthBindingStaysWithUserAndCloudTarget(t *testing.T) {
	h, owner := workbenchFixture(t)
	auth := &larkCLIAuthHandlers{deps: h.deps, assistant: h, flows: map[string]larkCLIAuthBinding{}, latest: map[int64]string{}}
	first, err := auth.bindingFor(nil, owner.ID, "connect", "")
	if err != nil {
		t.Fatal(err)
	}
	if first.FlowID == "" || first.UserID != owner.ID || first.Target.Pool != domain.ExecutionModeCloud || first.Target.RunnerID != "" {
		t.Fatalf("unexpected binding: %+v", first)
	}
	again, err := auth.bindingFor(nil, owner.ID, "connect", "")
	if err != nil || again.FlowID != first.FlowID {
		t.Fatalf("duplicate connect started another flow: %+v, %v", again, err)
	}
	if _, err := auth.bindingFor(nil, owner.ID+1, "status", first.FlowID); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("another platform user could access this flow: %v", err)
	}
	active := auth.flows[first.FlowID]
	active.Phase = "expired"
	auth.flows[first.FlowID] = active
	replacement, err := auth.bindingFor(nil, owner.ID, "connect", "")
	if err != nil || replacement.FlowID == first.FlowID {
		t.Fatalf("expired flow could not be restarted: %+v, %v", replacement, err)
	}
}

func TestLarkCLIAuthHTTPReturnsOnlyPublicState(t *testing.T) {
	bin := t.TempDir()
	cli := filepath.Join(bin, "lark-cli")
	script := "#!/bin/sh\nif [ \"$1\" = whoami ]; then\n  printf '%s\\n' '{\"available\":true,\"identity\":\"user\",\"onBehalfOf\":{\"userName\":\"Cloud User\",\"openId\":\"private-open-id\"}}'\n  exit 0\nfi\nexit 1\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("AGENTFLOW_ASSISTANT_SESSION_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_CONVERSATION_DIR", t.TempDir())
	h, owner := workbenchFixture(t)
	auth := &larkCLIAuthHandlers{deps: h.deps, assistant: h, flows: map[string]larkCLIAuthBinding{}, latest: map[int64]string{}}
	c, rec := workbenchContext(owner, "POST", "/api/assistant/cloud-lark/flows", bytes.NewBufferString("{}"))
	auth.connect(c)
	if rec.Code != 200 {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body.String())
	}
	if cache := rec.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("authorization response is cacheable: %q", cache)
	}
	var result runtime.LarkCLIAuthResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Available || result.Identity != "user" || result.UserName != "Cloud User" || result.Phase != "connected" || result.FlowID == "" {
		t.Fatalf("unexpected public state: %+v", result)
	}
	for _, forbidden := range []string{"private-open-id", "device_code", "appSecret", "refresh_token"} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Fatalf("secret field leaked in HTTP response: %q", forbidden)
		}
	}
	peer, rec := workbenchContext(domain.User{ID: owner.ID + 1, LoginName: "peer"}, "GET", "/api/assistant/cloud-lark?flowId="+result.FlowID, bytes.NewBuffer(nil))
	auth.status(peer)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "不存在") {
		t.Fatalf("peer could read the cloud authorization flow: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLarkCLIAuthCloudRunnerRequiresOwnerlessCompatibleRunner(t *testing.T) {
	h, owner := workbenchFixture(t)
	h.engine = engine.New(h.repo, runtime.NewManager(t.TempDir()))
	h.engine.ConfigureCloudRunnerPool(engine.CloudRunnerPool{Label: "cloud-lark", Projects: []string{"*"}})
	t.Cleanup(func() { h.engine.ConfigureCloudRunnerPool(engine.CloudRunnerPool{}) })
	auth := &larkCLIAuthHandlers{deps: h.deps, assistant: h, flows: map[string]larkCLIAuthBinding{}, latest: map[int64]string{}}
	runner := domain.Runner{ID: "cloud-lark-runner", Labels: []string{"cloud-lark"}, Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionConversationCLI}
	if err := h.repo.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.cloudTarget(owner.ID); err == nil || !strings.Contains(err.Error(), domain.RunnerVersionLarkCLIAuth) {
		t.Fatalf("old cloud runner was accepted: %v", err)
	}
	runner.RunnerVersion = domain.RunnerVersionLarkCLIAuth
	if err := h.repo.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	target, err := auth.cloudTarget(owner.ID)
	if err != nil || target.RunnerID != runner.ID {
		t.Fatalf("cloud runner allocation = %+v, %v", target, err)
	}
}
