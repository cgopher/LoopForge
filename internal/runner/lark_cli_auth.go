package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

func larkCLIAuthSessionName(flowID string) string {
	return domain.LarkCLIAuthSessionName(flowID)
}

func validLarkCLIAuthFlowID(id string) bool {
	if len(id) < 12 || len(id) > 96 {
		return false
	}
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func (d *Daemon) larkCLIAuth(ctx context.Context, request domain.RunnerWorkspaceRequest) domain.RunnerWorkspaceResponse {
	requestRun := request.LarkCLIAuth
	if requestRun == nil || requestRun.UserID <= 0 {
		return domain.RunnerWorkspaceResponse{Status: http.StatusBadRequest, Error: "invalid lark-cli authorization principal"}
	}
	switch requestRun.Action {
	case "connect", "cancel":
		if !validLarkCLIAuthFlowID(requestRun.FlowID) {
			return domain.RunnerWorkspaceResponse{Status: http.StatusBadRequest, Error: "invalid lark-cli authorization flow"}
		}
	case "status", "test":
		if requestRun.FlowID != "" && !validLarkCLIAuthFlowID(requestRun.FlowID) {
			return domain.RunnerWorkspaceResponse{Status: http.StatusBadRequest, Error: "invalid lark-cli authorization flow"}
		}
	default:
		return domain.RunnerWorkspaceResponse{Status: http.StatusBadRequest, Error: "invalid lark-cli authorization action"}
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d/%s", requestRun.UserID, larkCLIAuthSessionName(requestRun.FlowID))))
	root := filepath.Join(strings.TrimSpace(d.cfg.DefaultWorkspaceRoot), ".conversations", hex.EncodeToString(sum[:]))
	result, err := runtime.HandleLarkCLIAuth(ctx, root, runtime.LarkCLIAuthRequest{
		Action: requestRun.Action, FlowID: requestRun.FlowID, UserID: requestRun.UserID,
		AppID: requestRun.AppID, AppSecret: requestRun.AppSecret, Brand: requestRun.Brand,
	})
	if err != nil {
		return domain.RunnerWorkspaceResponse{Status: http.StatusConflict, Error: err.Error()}
	}
	return runnerWorkspacePayload(result)
}
