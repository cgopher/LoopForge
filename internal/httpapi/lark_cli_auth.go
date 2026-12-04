package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

type larkCLIAuthBinding struct {
	UserID int64
	FlowID string
	Target domain.AssistantExecutionTarget
	Phase  string
}

type larkCLIAuthHandlers struct {
	*deps
	runnerControls *runnerControlHub
	assistant      *assistantHandlers
	mu             sync.Mutex
	flows          map[string]larkCLIAuthBinding
	latest         map[int64]string
}

func (h *larkCLIAuthHandlers) status(c *gin.Context) {
	h.serve(c, "status", c.Query("flowId"))
}

func (h *larkCLIAuthHandlers) connect(c *gin.Context) {
	h.serve(c, "connect", "")
}

func (h *larkCLIAuthHandlers) test(c *gin.Context) {
	h.serve(c, "test", c.Query("flowId"))
}

func (h *larkCLIAuthHandlers) reset(c *gin.Context) {
	h.serve(c, "reset", "")
}

func (h *larkCLIAuthHandlers) cancel(c *gin.Context) {
	flowID := c.Param("flowID")
	if flowID == "" {
		var body struct {
			FlowID string `json:"flowId"`
		}
		_ = c.ShouldBindJSON(&body)
		flowID = body.FlowID
	}
	h.serve(c, "cancel", flowID)
}

func (h *larkCLIAuthHandlers) serve(c *gin.Context, action, flowID string) {
	c.Header("Cache-Control", "no-store")
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	binding, err := h.bindingFor(c, user.ID, action, strings.TrimSpace(flowID))
	if err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "授权流程不存在") {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	request := runtime.LarkCLIAuthRequest{Action: action, FlowID: binding.FlowID, UserID: user.ID}
	if action == "connect" {
		// Optional: authorize an application the tenant already owns. The
		// secret stays in memory for this flow and never enters the database.
		var body struct {
			AppID     string `json:"appId"`
			AppSecret string `json:"appSecret"`
			Brand     string `json:"brand"`
		}
		if err := c.ShouldBindJSON(&body); err == nil {
			request.AppID, request.AppSecret, request.Brand = body.AppID, body.AppSecret, body.Brand
		}
	}
	result, err := h.invoke(c, binding, request)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	h.mu.Lock()
	current := keepLarkCLIAuthBinding(binding, result)
	if result.FlowID != "" {
		h.flows[result.FlowID] = current
		h.latest[user.ID] = result.FlowID
	}
	h.mu.Unlock()
	c.JSON(http.StatusOK, result)
}

func keepLarkCLIAuthBinding(binding larkCLIAuthBinding, result runtime.LarkCLIAuthResult) larkCLIAuthBinding {
	binding.FlowID = result.FlowID
	binding.Phase = result.Phase
	return binding
}

func (h *larkCLIAuthHandlers) bindingFor(c *gin.Context, userID int64, action, flowID string) (larkCLIAuthBinding, error) {
	h.mu.Lock()
	if action == "connect" && flowID == "" {
		if active := h.latest[userID]; active != "" && larkCLIAuthActive(h.flows[active].Phase) {
			binding := h.flows[active]
			h.mu.Unlock()
			return binding, nil
		}
	}
	if flowID == "" && action != "connect" {
		flowID = h.latest[userID]
	}
	if flowID != "" {
		binding, ok := h.flows[flowID]
		h.mu.Unlock()
		if !ok || binding.UserID != userID {
			return larkCLIAuthBinding{}, fmt.Errorf("授权流程不存在或已过期")
		}
		return binding, nil
	}
	h.mu.Unlock()
	target, err := h.cloudTarget(userID)
	if err != nil {
		return larkCLIAuthBinding{}, err
	}
	binding := larkCLIAuthBinding{UserID: userID, Target: *target}
	if action == "connect" {
		flowID = newAssistantSessionID()
		binding.FlowID = flowID
		binding.Phase = "starting"
		h.mu.Lock()
		if h.flows == nil {
			h.flows = map[string]larkCLIAuthBinding{}
			h.latest = map[int64]string{}
		}
		h.flows[flowID] = binding
		h.latest[userID] = flowID
		h.mu.Unlock()
	}
	return binding, nil
}

func larkCLIAuthActive(phase string) bool {
	return phase == "" || phase == "starting" || phase == "awaiting_app_registration" || phase == "awaiting_user_authorization"
}

func larkCLIAuthRunnerID(binding larkCLIAuthBinding) string {
	return binding.Target.RunnerID
}

func (h *larkCLIAuthHandlers) cloudTarget(userID int64) (*domain.AssistantExecutionTarget, error) {
	if h.assistant == nil {
		return nil, fmt.Errorf("云端执行目标不可用")
	}
	target, err := h.assistant.newExecutionTarget(userID, "", &domain.AssistantExecutionTarget{Pool: domain.ExecutionModeCloud})
	if err != nil {
		return nil, err
	}
	if target.RunnerID == "" {
		return target, nil
	}
	runner, ok := h.repo.Runner(target.RunnerID)
	if !ok || runner.OwnerUserID != 0 {
		return nil, fmt.Errorf("首次配置只支持云端执行环境")
	}
	if runner.Status != domain.RunnerStatusOnline {
		return nil, fmt.Errorf("云端执行机器当前不可用")
	}
	if !runner.SupportsLarkCLIAuth() {
		return nil, fmt.Errorf("云端执行机器需升级至 %s 才能连接飞书", domain.RunnerVersionLarkCLIAuth)
	}
	return target, nil
}

func (h *larkCLIAuthHandlers) invoke(c *gin.Context, binding larkCLIAuthBinding, request runtime.LarkCLIAuthRequest) (runtime.LarkCLIAuthResult, error) {
	if binding.Target.RunnerID == "" {
		root := assistantConversationRoot(binding.UserID, domain.LarkCLIAuthSessionName(request.FlowID))
		return runtime.HandleLarkCLIAuth(c.Request.Context(), root, request)
	}
	response, err := h.runnerControls.requestWorkspace(c.Request.Context(), binding.Target.RunnerID, domain.RunnerWorkspaceRequest{
		Operation: domain.RunnerWorkspaceOperationLarkCLIAuth,
		LarkCLIAuth: &domain.LarkCLIAuthRequest{
			Action: request.Action, FlowID: request.FlowID, UserID: binding.UserID,
			AppID: request.AppID, AppSecret: request.AppSecret, Brand: request.Brand,
		},
	})
	if err != nil {
		return runtime.LarkCLIAuthResult{}, err
	}
	if response.Error != "" {
		return runtime.LarkCLIAuthResult{}, fmt.Errorf("%s", response.Error)
	}
	var result runtime.LarkCLIAuthResult
	if err := json.Unmarshal(response.Payload, &result); err != nil {
		return runtime.LarkCLIAuthResult{}, fmt.Errorf("云端授权返回无效")
	}
	return result, nil
}
