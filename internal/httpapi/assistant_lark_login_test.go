package httpapi

import (
	"testing"

	"agentflow/internal/domain"
)

func TestConversationLarkLoginImportsHostOnlyForRunnerOwner(t *testing.T) {
	h, owner := workbenchFixture(t)
	runner := domain.Runner{ID: "owner-runner-lark", OwnerUserID: owner.ID}
	if err := h.repo.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		userID     int64
		runnerID   string
		wantImport bool
	}{
		{name: "machine owner", userID: owner.ID, runnerID: runner.ID, wantImport: true},
		{name: "shared runner member gets an independent empty store", userID: owner.ID + 1, runnerID: runner.ID},
		{name: "local execution never imports another account's host login", userID: owner.ID},
		{name: "missing actor is disabled", userID: 0, runnerID: runner.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			login := h.conversationLarkLogin(&AgentToolSession{UserID: tc.userID, ExecutionRunnerID: tc.runnerID})
			if tc.userID <= 0 {
				if login != nil {
					t.Fatalf("missing actor received login state: %+v", login)
				}
				return
			}
			if login == nil || login.UserID != tc.userID || login.ImportHost != tc.wantImport {
				t.Fatalf("login = %+v, want user=%d import=%t", login, tc.userID, tc.wantImport)
			}
		})
	}
}
