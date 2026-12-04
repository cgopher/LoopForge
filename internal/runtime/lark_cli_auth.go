package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LarkCLIAuthRequest controls one execution-machine-local lark-cli login flow.
type LarkCLIAuthRequest struct {
	Action string `json:"action"`
	FlowID string `json:"flowId"`
	UserID int64  `json:"userId"`
	// AppID/AppSecret authorize an application the tenant already owns. They
	// are used once for config init and never stored or returned.
	AppID     string `json:"appId,omitempty"`
	AppSecret string `json:"appSecret,omitempty"`
	Brand     string `json:"brand,omitempty"`
}

// LarkCLIAuthResult contains only public login state. In particular, command
// output, tokens, application secrets and device codes never cross this API.
type LarkCLIAuthResult struct {
	FlowID          string     `json:"flowId,omitempty"`
	Phase           string     `json:"phase"`
	VerificationURI string     `json:"verificationUri,omitempty"`
	UserCode        string     `json:"userCode,omitempty"`
	QRDataURL       string     `json:"qrDataUrl,omitempty"`
	ExpiresAt       *time.Time `json:"expiresAt,omitempty"`
	Available       bool       `json:"available"`
	Identity        string     `json:"identity,omitempty"`
	UserName        string     `json:"userName,omitempty"`
	Error           string     `json:"error,omitempty"`
}

const (
	larkCLIAuthFlowLifetime    = 15 * time.Minute
	larkCLIAuthSnapshotTTL     = 2 * time.Minute
	larkCLIAuthProbeTimeout    = 12 * time.Second
	larkCLIAuthQRTimeout       = 15 * time.Second
	larkCLIAuthMaxOutputLine   = 1 << 20
	larkCLIAuthMaxWhoamiOutput = 1 << 20
	larkCLIAuthMaxQRBytes      = 4 << 20
)

var (
	larkCLIAuthFlowIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	larkCLIAuthCodePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	larkCLIAuthScopePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*(:[A-Za-z0-9_.-]+)+$`)
	larkCLIAuthAppIDPattern  = regexp.MustCompile(`^cli_[A-Za-z0-9]{4,64}$`)
	larkCLIAuthURLPattern    = regexp.MustCompile(`https://[^\s<>"']+`)
	larkCLIAuthUsers         = struct {
		sync.Mutex
		byStore map[string]*larkCLIAuthUser
	}{byStore: map[string]*larkCLIAuthUser{}}
)

type larkCLIAuthUser struct {
	connectMu sync.Mutex
	mu        sync.Mutex
	current   *larkCLIAuthFlow
}

type larkCLIAuthPublic struct {
	Available bool
	Identity  string
	UserName  string
}

type larkCLIAuthFlow struct {
	flowID        string
	userID        int64
	root          string
	binary        string
	ctx           context.Context
	cancel        context.CancelFunc
	deadline      time.Time
	startWithInit bool
	appID         string
	appSecret     string
	brand         string

	mu          sync.Mutex
	result      LarkCLIAuthResult
	terminal    bool
	finishedAt  time.Time
	qrURL       string
	expiryTimer *time.Timer
	// cliDetail is a sanitized lark-cli error classification for the operator.
	cliDetail string
}

// HandleLarkCLIAuth executes short probes synchronously and delegates every
// long-running login process to a daemon-owned flow. The flow context is rooted
// at Background, not at the RPC context, so returning or cancelling an RPC does
// not terminate device authorization polling.
func HandleLarkCLIAuth(ctx context.Context, root string, req LarkCLIAuthRequest) (LarkCLIAuthResult, error) {
	if req.UserID <= 0 {
		return LarkCLIAuthResult{}, fmt.Errorf("invalid lark-cli auth user")
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "connect", "status", "test", "cancel", "reset":
	default:
		return LarkCLIAuthResult{}, fmt.Errorf("invalid lark-cli auth action")
	}
	if req.FlowID != "" && !larkCLIAuthFlowIDPattern.MatchString(req.FlowID) || req.FlowID == "" && (action == "connect" || action == "cancel") {
		return LarkCLIAuthResult{}, fmt.Errorf("invalid lark-cli auth flowId")
	}
	if strings.TrimSpace(root) == "" {
		return LarkCLIAuthResult{}, fmt.Errorf("invalid lark-cli auth root")
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return LarkCLIAuthResult{}, fmt.Errorf("invalid lark-cli auth root")
	}
	user := larkCLIAuthUserFor(absoluteRoot, req.UserID)
	switch action {
	case "connect":
		return user.connect(ctx, absoluteRoot, req)
	case "status":
		if flow := user.flow(req.FlowID); flow != nil {
			return flow.snapshot(), nil
		}
		return larkCLIAuthCurrentResult(ctx, absoluteRoot, req.UserID, req.FlowID), nil
	case "test":
		if req.FlowID != "" {
			if flow := user.flow(req.FlowID); flow != nil && flow.active() {
				return flow.snapshot(), nil
			}
		}
		return larkCLIAuthCurrentResult(ctx, absoluteRoot, req.UserID, req.FlowID), nil
	case "cancel":
		return user.cancelFlow(ctx, absoluteRoot, req), nil
	case "reset":
		return user.resetFlow(ctx, absoluteRoot, req), nil
	default:
		panic("unreachable")
	}
}

func larkCLIAuthUserFor(root string, userID int64) *larkCLIAuthUser {
	shared := filepath.Join(filepath.Dir(root), ".lark-auth", strconv.FormatInt(userID, 10))
	larkCLIAuthUsers.Lock()
	defer larkCLIAuthUsers.Unlock()
	user := larkCLIAuthUsers.byStore[shared]
	if user == nil {
		user = &larkCLIAuthUser{}
		larkCLIAuthUsers.byStore[shared] = user
	}
	return user
}

func (u *larkCLIAuthUser) connect(ctx context.Context, root string, req LarkCLIAuthRequest) (LarkCLIAuthResult, error) {
	u.connectMu.Lock()
	defer u.connectMu.Unlock()
	u.mu.Lock()
	if u.current != nil && u.current.active() {
		result := u.current.snapshot()
		u.mu.Unlock()
		return result, nil
	}
	u.mu.Unlock()

	binary, _ := exec.LookPath("lark-cli")
	if binary != "" {
		public, _, err := larkCLIAuthProbe(ctx, root, req.UserID, binary)
		if err == nil && public.Available && public.Identity == "user" {
			return larkCLIAuthPublicResult(req.FlowID, public), nil
		}
	}
	hasApp := larkCLIAuthHasApp(root, req.UserID)
	appID, appSecret, brand := larkCLIAuthExistingApp(req)
	if appID != "" && appSecret != "" {
		// The tenant supplied its own application: register nothing new, and
		// re-point the store when it does not hold this app yet.
		hasApp = hasApp && larkCLIAuthStoredAppID(root, req.UserID) == appID
	}
	flowCtx, cancel := context.WithTimeout(context.Background(), larkCLIAuthFlowLifetime)
	now := time.Now()
	flow := &larkCLIAuthFlow{
		flowID:        req.FlowID,
		userID:        req.UserID,
		root:          root,
		binary:        binary,
		ctx:           flowCtx,
		cancel:        cancel,
		deadline:      now.Add(larkCLIAuthFlowLifetime),
		startWithInit: !hasApp,
		appID:         appID,
		appSecret:     appSecret,
		brand:         brand,
	}
	flow.result = LarkCLIAuthResult{FlowID: req.FlowID, Phase: "starting"}
	flow.setExpiresAt(flow.deadline)

	u.mu.Lock()
	// Another RPC may have finished its probe while this one was probing.
	if u.current != nil && u.current.active() {
		result := u.current.snapshot()
		u.mu.Unlock()
		cancel()
		return result, nil
	}
	u.current = flow
	u.mu.Unlock()
	go flow.run()
	return flow.snapshot(), nil
}

// flow retains terminal snapshots briefly so a polling RPC can observe the
// outcome. It never retains more than one current flow for a user/store.
func (u *larkCLIAuthUser) flow(flowID string) *larkCLIAuthFlow {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.current == nil {
		return nil
	}
	if u.current.stale() {
		u.current = nil
		return nil
	}
	if flowID != "" && u.current.flowID != flowID {
		return nil
	}
	return u.current
}

// resetFlow discards this user's stored lark-cli state after a failed or
// unusable initialization, so a retry starts from a clean application.
func (u *larkCLIAuthUser) resetFlow(ctx context.Context, root string, req LarkCLIAuthRequest) LarkCLIAuthResult {
	u.connectMu.Lock()
	defer u.connectMu.Unlock()
	u.mu.Lock()
	flow := u.current
	u.current = nil
	u.mu.Unlock()
	if flow != nil {
		flow.cancelByUser()
	}
	storeRel := larkLoginStorageRel(runtime.GOOS)
	_ = cleanupConversationLarkLoginFiles(root, storeRel)
	shared := filepath.Join(filepath.Dir(root), ".lark-auth", strconv.FormatInt(req.UserID, 10))
	_ = os.RemoveAll(shared)
	_ = os.RemoveAll(filepath.Join(root, "home"))
	return LarkCLIAuthResult{Phase: "disconnected"}
}

func (u *larkCLIAuthUser) cancelFlow(ctx context.Context, root string, req LarkCLIAuthRequest) LarkCLIAuthResult {
	if flow := u.flow(req.FlowID); flow != nil {
		if flow.active() {
			flow.cancelByUser()
		}
		return flow.snapshot()
	}
	// Unknown/already-forgotten IDs are harmless and cannot affect another flow.
	return larkCLIAuthCurrentResult(ctx, root, req.UserID, req.FlowID)
}

func (f *larkCLIAuthFlow) active() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.terminal && f.ctx.Err() == nil
}

func (f *larkCLIAuthFlow) stale() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.terminal && !f.finishedAt.IsZero() && time.Since(f.finishedAt) > larkCLIAuthSnapshotTTL
}

func (f *larkCLIAuthFlow) snapshot() LarkCLIAuthResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	result := f.result
	if f.result.ExpiresAt != nil {
		expiresAt := *f.result.ExpiresAt
		result.ExpiresAt = &expiresAt
	}
	return result
}

// larkCLIAuthErrorLine classifies a lark-cli JSON error envelope. Only the
// type/subtype and a short message are kept: raw output may carry identifiers
// or values the panel must not receive.
func larkCLIAuthErrorLine(line string) (string, bool) {
	var envelope struct {
		OK    bool `json:"ok"`
		Error struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			Message string `json:"message"`
		} `json:"error"`
	}
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "{") || json.Unmarshal([]byte(trimmed), &envelope) != nil || envelope.OK {
		return "", false
	}
	kind := strings.TrimSpace(envelope.Error.Type + "/" + envelope.Error.Subtype)
	kind = strings.Trim(kind, "/")
	message := larkCLIAuthSanitize(envelope.Error.Message, 160)
	switch {
	case kind != "" && message != "":
		return kind + ": " + message, true
	case kind != "":
		return kind, true
	case message != "":
		return message, true
	}
	return "", false
}

// larkCLIAuthSanitize strips URLs and collapses whitespace before a diagnostic
// string reaches the browser.
func larkCLIAuthSanitize(value string, max int) string {
	value = larkCLIAuthURLPattern.ReplaceAllString(value, "<url>")
	value = strings.Join(strings.Fields(value), " ")
	if runes := []rune(value); len(runes) > max {
		value = string(runes[:max]) + "…"
	}
	return value
}

// failFromCLI reports the fallback plus the CLI's own classification, so the
// panel can distinguish a missing scope from a network or tenant problem.
func (f *larkCLIAuthFlow) failFromCLI(fallback string) {
	f.mu.Lock()
	detail := f.cliDetail
	f.cliDetail = ""
	f.mu.Unlock()
	message := fallback
	if detail != "" {
		message = fallback + "：" + detail
	}
	switch {
	case strings.Contains(detail, "missing_scope"), strings.Contains(detail, "scope"):
		message += "（应用中未开通或未授予该权限；可改用已有应用重试）"
	}
	f.fail(message)
}

// larkCLIAuthExistingApp returns the app credentials a tenant supplied for
// this flow, or empty values when the flow registers a new app.
func larkCLIAuthExistingApp(req LarkCLIAuthRequest) (string, string, string) {
	appID := strings.TrimSpace(req.AppID)
	secret := strings.TrimSpace(req.AppSecret)
	if appID == "" || secret == "" || len(secret) > 512 || !larkCLIAuthAppIDPattern.MatchString(appID) {
		return "", "", ""
	}
	brand := strings.ToLower(strings.TrimSpace(req.Brand))
	if brand != "lark" {
		brand = "feishu"
	}
	return appID, secret, brand
}

// larkCLIAuthStoredAppID reports the appId of the user's persisted store.
func larkCLIAuthStoredAppID(root string, userID int64) string {
	shared := filepath.Join(filepath.Dir(root), ".lark-auth", strconv.FormatInt(userID, 10))
	store, err := os.OpenRoot(shared)
	if err != nil {
		return ""
	}
	defer store.Close()
	data, err := readLarkLoginFile(store, filepath.ToSlash(larkLoginConfigRel))
	if err != nil {
		return ""
	}
	var config struct {
		AppID string `json:"appId"`
	}
	if json.Unmarshal(data, &config) != nil {
		return ""
	}
	return strings.TrimSpace(config.AppID)
}

// larkCLIAuthReadScopes is the least privilege set needed to fetch a document
// or wiki page with user identity: docx content, wiki node resolution and the
// metadata/image downloads that page rendering uses. Whole domains such as
// "docs" also ask the user for comment, write, move and delete scopes, which a
// reader does not need and may not be enabled on the tenant's app.
var larkCLIAuthReadScopes = []string{
	"docx:document:readonly",
	"docs:document.media:download",
	"drive:drive.metadata:readonly",
	"drive:file:download",
	"wiki:node:read",
	"wiki:node:retrieve",
	"wiki:space:retrieve",
}

// larkCLIAuthLoginArgs renders the authorization request. An administrator can
// narrow or extend the set per tenant with AGENTFLOW_LARK_CLI_SCOPES without
// rebuilding; invalid values are ignored so a typo cannot request a scope the
// platform did not intend.
func larkCLIAuthLoginArgs() []string {
	scopes := larkCLIAuthReadScopes
	if raw := os.Getenv("AGENTFLOW_LARK_CLI_SCOPES"); strings.TrimSpace(raw) != "" {
		var parsed []string
		for _, scope := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
			scope = strings.TrimSpace(scope)
			if larkCLIAuthScopePattern.MatchString(scope) {
				parsed = append(parsed, scope)
			}
		}
		if len(parsed) > 0 {
			scopes = parsed
		}
	}
	return []string{"auth", "login", "--scope", strings.Join(scopes, " "), "--json"}
}

func (f *larkCLIAuthFlow) run() {
	defer f.cancel()
	if f.binary == "" {
		f.fail("lark-cli is unavailable")
		return
	}
	if f.startWithInit {
		args, stdin, phase := []string{"config", "init", "--new"}, "", "awaiting_app_registration"
		if f.appID != "" && f.appSecret != "" {
			// Authorize the application the tenant already owns; the secret goes
			// through stdin so it never appears in the process list.
			args = []string{"config", "init", "--app-id", f.appID, "--app-secret-stdin", "--brand", f.brand}
			stdin = f.appSecret + "\n"
			// A non-interactive init prints no verification URL.
			phase = "starting"
		}
		err := f.execute(args, stdin, phase)
		f.appSecret = ""
		if err != nil {
			f.failFromCLI("lark-cli app initialization failed")
			return
		}
	}
	// A successful app init is written back by execute's cleanup before this
	// fresh staging phase. Never leave the previous URL/code visible here.
	f.setConnecting()
	if err := f.execute(larkCLIAuthLoginArgs(), "", "awaiting_user_authorization"); err != nil {
		f.failFromCLI("lark-cli user authorization failed")
		return
	}
	f.setConnecting()
	public, _, err := larkCLIAuthProbe(f.ctx, f.root, f.userID, f.binary)
	if err != nil || !public.Available || public.Identity != "user" {
		f.fail("lark-cli login could not be verified")
		return
	}
	f.succeed(public)
}

func (f *larkCLIAuthFlow) execute(args []string, stdin, verificationPhase string) error {
	if err := larkCLIAuthPrepareDirs(f.root); err != nil {
		return err
	}
	cleanup, err := prepareConversationLarkLogin(f.ctx, f.root, &ConversationLarkLogin{UserID: f.userID, ImportHost: false}, false)
	if err != nil {
		return err
	}
	observer := func(line string) { f.observeLine(line, verificationPhase) }
	stdout := &larkCLIAuthOutput{observe: observer}
	stderr := &larkCLIAuthOutput{observe: observer}
	cmd := exec.CommandContext(f.ctx, f.binary, args...)
	cmd.Dir = filepath.Join(f.root, "ws")
	cmd.Env = larkCLIAuthCommandEnvironment(f.root)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return errors.Join(err, cleanup())
	}
	waitErr := cmd.Wait()
	// os/exec has drained both streams before Wait returns. Flush a final line
	// without a newline only after that drain and before credential writeback.
	stdout.flush()
	stderr.flush()
	return errors.Join(waitErr, cleanup())
}

func (f *larkCLIAuthFlow) observeLine(line, phase string) {
	if detail, ok := larkCLIAuthErrorLine(line); ok {
		f.mu.Lock()
		f.cliDetail = detail
		f.mu.Unlock()
		return
	}
	if phase == "awaiting_user_authorization" && f.observeDeviceAuthorization(line) {
		return
	}
	for _, candidate := range larkCLIAuthURLPattern.FindAllString(line, 16) {
		verificationURI, userCode, ok := larkCLIAuthVerificationURL(candidate, "")
		if ok {
			f.showVerification(phase, verificationURI, userCode, time.Time{})
			return
		}
	}
}

func (f *larkCLIAuthFlow) observeDeviceAuthorization(line string) bool {
	var event struct {
		Event                   string `json:"event"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		VerificationURI         string `json:"verification_uri"`
		UserCode                string `json:"user_code"`
		ExpiresIn               int64  `json:"expires_in"`
		// device_code and all application/token fields are deliberately absent.
	}
	if json.Unmarshal([]byte(strings.TrimSpace(line)), &event) != nil || event.Event != "device_authorization" {
		return false
	}
	verificationURI, userCode, _ := larkCLIAuthVerificationURL(event.VerificationURIComplete, event.UserCode)
	if verificationURI == "" {
		verificationURI, userCode, _ = larkCLIAuthVerificationURL(event.VerificationURI, event.UserCode)
	}
	var expiresAt time.Time
	if event.ExpiresIn > 0 {
		expiresAt = time.Now().Add(time.Duration(event.ExpiresIn) * time.Second)
	}
	f.showVerification("awaiting_user_authorization", verificationURI, userCode, expiresAt)
	return true
}

func (f *larkCLIAuthFlow) showVerification(phase, verificationURI, userCode string, expiresAt time.Time) {
	if verificationURI != "" {
		var normalizedCode string
		var ok bool
		verificationURI, normalizedCode, ok = larkCLIAuthVerificationURL(verificationURI, userCode)
		if !ok {
			verificationURI = ""
		} else if userCode == "" {
			userCode = normalizedCode
		}
	}
	if !larkCLIAuthCodePattern.MatchString(userCode) {
		userCode = ""
	}
	needQR := false
	f.mu.Lock()
	if f.terminal {
		f.mu.Unlock()
		return
	}
	f.result.Phase = phase
	f.result.Error = ""
	f.result.Available = false
	if verificationURI != "" {
		if f.qrURL != verificationURI {
			f.qrURL = verificationURI
			f.result.QRDataURL = ""
			needQR = true
		}
		f.result.VerificationURI = verificationURI
	}
	if userCode != "" {
		f.result.UserCode = userCode
	}
	if !expiresAt.IsZero() {
		f.setExpiresAtLocked(expiresAt)
	}
	f.mu.Unlock()
	// Generating a QR code is best-effort. It uses the same binary and isolated
	// environment but never replaces the URL/code when it fails.
	if needQR {
		if dataURL := f.makeQRCode(verificationURI); dataURL != "" {
			f.mu.Lock()
			if !f.terminal && f.qrURL == verificationURI && f.result.VerificationURI == verificationURI {
				f.result.QRDataURL = dataURL
			}
			f.mu.Unlock()
		}
	}
}

func (f *larkCLIAuthFlow) makeQRCode(verificationURI string) string {
	ctx, cancel := context.WithTimeout(f.ctx, larkCLIAuthQRTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.binary, "auth", "qrcode", verificationURI,
		"--output", "flow-qr.png", "--size", "256")
	cmd.Dir = filepath.Join(f.root, "ws")
	cmd.Env = larkCLIAuthCommandEnvironment(f.root)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		larkCLIAuthRemoveQR(filepath.Join(f.root, "ws"))
		return ""
	}
	data, err := larkCLIAuthReadQR(filepath.Join(f.root, "ws"))
	if err != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
}

func (f *larkCLIAuthFlow) setConnecting() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.terminal {
		return
	}
	f.result.Phase = "starting"
	f.result.VerificationURI = ""
	f.result.UserCode = ""
	f.result.QRDataURL = ""
	f.result.Error = ""
	f.qrURL = ""
	f.setExpiresAtLocked(f.deadline)
}

func (f *larkCLIAuthFlow) setExpiresAt(expiresAt time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setExpiresAtLocked(expiresAt)
}

func (f *larkCLIAuthFlow) setExpiresAtLocked(expiresAt time.Time) {
	if expiresAt.After(f.deadline) {
		expiresAt = f.deadline
	}
	expiresAt = expiresAt.UTC()
	f.result.ExpiresAt = &expiresAt
	if f.expiryTimer != nil {
		f.expiryTimer.Stop()
		f.expiryTimer = nil
	}
	remaining := time.Until(expiresAt)
	if remaining < 0 {
		remaining = 0
	}
	f.expiryTimer = time.AfterFunc(remaining, func() { f.expireAt(expiresAt) })
}

func (f *larkCLIAuthFlow) expireAt(expiresAt time.Time) {
	f.mu.Lock()
	if f.terminal || f.result.ExpiresAt == nil || !f.result.ExpiresAt.Equal(expiresAt) {
		f.mu.Unlock()
		return
	}
	f.finishLocked("expired", "lark-cli authorization expired", larkCLIAuthPublic{})
	cancel := f.cancel
	f.mu.Unlock()
	cancel()
}

func (f *larkCLIAuthFlow) cancelByUser() {
	f.mu.Lock()
	if f.terminal {
		f.mu.Unlock()
		return
	}
	f.finishLocked("cancelled", "lark-cli authorization canceled", larkCLIAuthPublic{})
	cancel := f.cancel
	f.mu.Unlock()
	cancel()
}

func (f *larkCLIAuthFlow) fail(message string) {
	f.mu.Lock()
	if !f.terminal {
		if errors.Is(f.ctx.Err(), context.DeadlineExceeded) {
			f.finishLocked("expired", "lark-cli authorization expired", larkCLIAuthPublic{})
		} else {
			f.finishLocked("failed", message, larkCLIAuthPublic{})
		}
	}
	f.mu.Unlock()
}

func (f *larkCLIAuthFlow) succeed(public larkCLIAuthPublic) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.terminal {
		f.finishLocked("connected", "", public)
	}
}

func (f *larkCLIAuthFlow) finishLocked(phase, message string, public larkCLIAuthPublic) {
	f.terminal = true
	f.finishedAt = time.Now()
	f.result.Phase = phase
	f.result.Error = message
	f.result.VerificationURI = ""
	f.result.UserCode = ""
	f.result.QRDataURL = ""
	f.result.ExpiresAt = nil
	f.result.Available = public.Available
	f.result.Identity = public.Identity
	f.result.UserName = public.UserName
	f.qrURL = ""
	if f.expiryTimer != nil {
		f.expiryTimer.Stop()
		f.expiryTimer = nil
	}
}

func larkCLIAuthVerificationURL(raw, fallbackCode string) (string, string, bool) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "),.;")
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Fragment != "" {
		return "", "", false
	}
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "open.feishu.cn", "open.larksuite.com", "accounts.feishu.cn", "accounts.larksuite.com":
	default:
		return "", "", false
	}
	if port := parsed.Port(); port != "" && port != "443" {
		return "", "", false
	}
	switch strings.TrimSuffix(parsed.EscapedPath(), "/") {
	case "/page/cli", "/oauth/v1/device/verify":
	default:
		return "", "", false
	}
	userCode := parsed.Query().Get("user_code")
	if !larkCLIAuthCodePattern.MatchString(userCode) {
		userCode = fallbackCode
	}
	if !larkCLIAuthCodePattern.MatchString(userCode) {
		return "", "", false
	}
	// Keep the validated verification URL opaque: optional CLI tracking and
	// provider parameters must survive just like the official command emits.
	return parsed.String(), userCode, true
}

func larkCLIAuthPrepareDirs(root string) error {
	if err := os.MkdirAll(filepath.Join(root, "home", "tmp"), 0o700); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(root, "ws"), 0o700)
}

func larkCLIAuthCommandEnvironment(root string) []string {
	values := conversationLarkLoginEnvironment(root)
	values["HOME"] = filepath.Join(root, "home")
	values["TMPDIR"] = filepath.Join(root, "home", "tmp")
	values["PWD"] = filepath.Join(root, "ws")
	return appendEnvironment(controlledBaseEnvironment(os.Environ()), values)
}

func larkCLIAuthHasApp(root string, userID int64) bool {
	shared := filepath.Join(filepath.Dir(root), ".lark-auth", strconv.FormatInt(userID, 10))
	store, err := os.OpenRoot(shared)
	if err != nil {
		return false
	}
	defer store.Close()
	info, err := store.Lstat(filepath.ToSlash(larkLoginConfigRel))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func larkCLIAuthCurrentResult(ctx context.Context, root string, userID int64, flowID string) LarkCLIAuthResult {
	binary, _ := exec.LookPath("lark-cli")
	if binary == "" {
		return LarkCLIAuthResult{FlowID: flowID, Phase: "disconnected", Error: "lark-cli is unavailable"}
	}
	public, _, err := larkCLIAuthProbe(ctx, root, userID, binary)
	if err != nil {
		return LarkCLIAuthResult{FlowID: flowID, Phase: "disconnected", Error: "lark-cli status is unavailable"}
	}
	return larkCLIAuthPublicResult(flowID, public)
}

func larkCLIAuthPublicResult(flowID string, public larkCLIAuthPublic) LarkCLIAuthResult {
	result := LarkCLIAuthResult{
		FlowID:    flowID,
		Phase:     "disconnected",
		Available: public.Available,
		Identity:  public.Identity,
		UserName:  public.UserName,
	}
	if public.Available && public.Identity == "user" {
		result.Phase = "connected"
	}
	return result
}

func larkCLIAuthProbe(ctx context.Context, root string, userID int64, binary string) (larkCLIAuthPublic, bool, error) {
	var public larkCLIAuthPublic
	if err := larkCLIAuthPrepareDirs(root); err != nil {
		return public, false, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, larkCLIAuthProbeTimeout)
	defer cancel()
	cleanup, err := prepareConversationLarkLogin(probeCtx, root, &ConversationLarkLogin{UserID: userID, ImportHost: false}, false)
	if err != nil {
		return public, false, err
	}
	hasApp := larkCLIAuthHasApp(root, userID)
	output := &larkCLIAuthCappedBuffer{}
	cmd := exec.CommandContext(probeCtx, binary, "whoami", "--as", "user")
	cmd.Dir = filepath.Join(root, "ws")
	cmd.Env = larkCLIAuthCommandEnvironment(root)
	cmd.Stdout, cmd.Stderr = output, io.Discard
	cmd.WaitDelay = time.Second
	runErr := cmd.Run()
	cleanupErr := cleanup()
	if err := errors.Join(runErr, cleanupErr); err != nil {
		return public, hasApp, err
	}
	if output.overflow {
		return public, hasApp, fmt.Errorf("oversized lark-cli whoami response")
	}
	var response struct {
		Available  bool   `json:"available"`
		Identity   string `json:"identity"`
		UserName   string `json:"userName"`
		OnBehalfOf struct {
			UserName string `json:"userName"`
		} `json:"onBehalfOf"`
		// Tokens, app secrets and every other whoami field are not public.
	}
	if err := json.Unmarshal(bytes.TrimSpace(output.buffer.Bytes()), &response); err != nil {
		return public, hasApp, fmt.Errorf("invalid lark-cli whoami response")
	}
	public.Available = response.Available
	public.Identity = larkCLIAuthPublicString(response.Identity, 256)
	public.UserName = larkCLIAuthPublicString(response.UserName, 2048)
	if public.UserName == "" {
		public.UserName = larkCLIAuthPublicString(response.OnBehalfOf.UserName, 2048)
	}
	return public, hasApp, nil
}

func larkCLIAuthPublicString(value string, maxBytes int) string {
	value = strings.TrimSpace(value)
	if len(value) > maxBytes {
		return ""
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return value
}

// larkCLIAuthOutput incrementally parses bounded lines and discards everything
// else. It never accumulates full CLI stdout/stderr for diagnostics.
type larkCLIAuthOutput struct {
	pending []byte
	discard bool
	observe func(string)
}

func (w *larkCLIAuthOutput) Write(p []byte) (int, error) {
	original := len(p)
	for len(p) > 0 {
		newline := bytes.IndexByte(p, '\n')
		part := p
		if newline >= 0 {
			part = p[:newline]
		}
		if !w.discard {
			if len(w.pending)+len(part) > larkCLIAuthMaxOutputLine {
				w.pending = nil
				w.discard = true
			} else {
				w.pending = append(w.pending, part...)
			}
		}
		if newline < 0 {
			break
		}
		w.emit()
		p = p[newline+1:]
	}
	return original, nil
}

func (w *larkCLIAuthOutput) flush() {
	if len(w.pending) > 0 || w.discard {
		w.emit()
	}
}

func (w *larkCLIAuthOutput) emit() {
	if !w.discard && len(w.pending) > 0 && w.observe != nil {
		w.observe(strings.TrimSuffix(string(w.pending), "\r"))
	}
	w.pending = nil
	w.discard = false
}

type larkCLIAuthCappedBuffer struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *larkCLIAuthCappedBuffer) Write(p []byte) (int, error) {
	remaining := larkCLIAuthMaxWhoamiOutput - b.buffer.Len()
	if remaining > 0 {
		if len(p) > remaining {
			b.buffer.Write(p[:remaining])
			b.overflow = true
		} else {
			b.buffer.Write(p)
		}
	} else {
		b.overflow = true
	}
	return len(p), nil
}

func larkCLIAuthRemoveQR(workspace string) {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return
	}
	_ = root.Remove("flow-qr.png")
	_ = root.Close()
}

func larkCLIAuthReadQR(workspace string) (data []byte, err error) {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	defer func() { err = errors.Join(err, root.Remove("flow-qr.png")) }()
	info, err := root.Lstat("flow-qr.png")
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > larkCLIAuthMaxQRBytes {
		return nil, fmt.Errorf("invalid lark-cli QR file")
	}
	file, err := root.Open("flow-qr.png")
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, larkCLIAuthMaxQRBytes+1))
	closeErr := file.Close()
	if err = errors.Join(readErr, closeErr); err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > larkCLIAuthMaxQRBytes {
		return nil, fmt.Errorf("invalid lark-cli QR data")
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > 4096 || config.Height > 4096 {
		return nil, fmt.Errorf("invalid lark-cli QR PNG")
	}
	return data, nil
}
