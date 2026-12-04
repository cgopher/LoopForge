package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const larkCLIAuthFakeScript = `#!/bin/sh
set -eu
state=$LARK_TEST_STATE
config=${LARKSUITE_CLI_CONFIG_DIR:?}/config.json
record=${LARK_TEST_RECORD:-1}
if [ "$record" = 1 ]; then
    printf '%s|%s|%s|%s\n' "$*" "$(pwd)" "$HOME" "$TMPDIR" >> "$state/commands.log"
fi
[ -z "${OPENCLAW_HOME:-}" ]
[ -z "${HERMES_HOME:-}" ]
[ -z "${LARK_CHANNEL:-}" ]
if [ "${1:-}" = whoami ]; then
    [ "$#" = 3 ]
    [ "$2" = --as ]
    [ "$3" = user ]
    if [ -f "$config" ]; then
        case "$(cat "$config")" in
            *'"authenticated":true'*)
                printf '%s\n' '{"available":true,"identity":"user","userName":"Fixture User","appSecret":"fake-secret","token":"token-must-not-leak"}'
                ;;
            *) printf '%s\n' '{"available":false,"identity":"none","appSecret":"fake-secret"}' ;;
        esac
    else
        printf '%s\n' '{"available":false,"identity":"none","appSecret":"fake-secret"}'
    fi
    exit 0
fi
if [ "${1:-}" = config ] && [ "${2:-}" = init ] && [ "${3:-}" = --new ] && [ "$#" = 3 ]; then
    printf '%s\n' 'register appSecret=fake-secret; device_code=device-code-value' >&2
    printf '%s\n' 'Open https://open.feishu.cn/page/cli?user_code=APP-CODE-123 and enter APP-CODE-123'
    if [ -f "$state/fail-config" ]; then
        printf '%s\n' 'init failed: appSecret=fake-secret device_code=device-code-value' >&2
        exit 23
    fi
    while [ ! -f "$state/allow-app" ]; do sleep 0.02; done
    mkdir -p "$(dirname "$config")"
    printf '%s\n' '{"appId":"fixture-app","authenticated":false}' > "$config"
    exit 0
fi
if [ "${1:-}" = config ] && [ "${2:-}" = init ] && [ "${3:-}" = --app-id ]; then
    [ "$#" = 7 ]
    [ "${5:-}" = --app-secret-stdin ]
    [ "${6:-}" = --brand ]
    secret=$(cat)
    [ -n "$secret" ]
    printf '%s' "$secret" > "$state/app-secret-received"
    [ ! -f "$state/fail-existing-app" ]
    mkdir -p "$(dirname "$config")"
    printf '{"appId":"%s","authenticated":false}\n' "$4" > "$config"
    exit 0
fi
if [ "${1:-}" = auth ] && [ "${2:-}" = login ]; then
    [ "${3:-}" = --scope ]
    printf '%s\n' "$4" > "$state/scopes.log"
    [ -f "$config" ]
    if [ -f "$state/fail-login-scope" ]; then
        printf '%s\n' '{"ok":false,"error":{"type":"validation","subtype":"missing_scope","message":"invalid scope see https://example.com/console?app=1"}}' >&2
        exit 21
    fi
    printf '%s\n' '{"event":"device_authorization","verification_uri_complete":"https://open.feishu.cn/page/cli?user_code=USER-CODE-456","user_code":"USER-CODE-456","expires_in":600,"device_code":"device-code-value","appSecret":"fake-secret"}'
    while [ ! -f "$state/allow-user" ]; do sleep 0.02; done
    app_id=$(sed -n 's/.*"appId":"\([^"]*\)".*/\1/p' "$config" | head -1)
    [ -n "$app_id" ] || app_id=fixture-app
    printf '{"appId":"%s","authenticated":true}\n' "$app_id" > "$config"
    printf '%s\n' '{"event":"token","access_token":"token-must-not-leak","device_code":"device-code-value"}'
    exit 0
fi
if [ "${1:-}" = auth ] && [ "${2:-}" = qrcode ]; then
    [ "$#" = 7 ]
    [ "$4" = --output ]
    [ "$5" = flow-qr.png ]
    [ "$6" = --size ]
    [ "$7" = 256 ]
    case "$5" in */*|*\\*|..*) exit 65 ;; esac
    printf '%s|%s|%s|%s\n' "$3" "$(pwd)" "$HOME" "$TMPDIR" >> "$state/qr.log"
    if [ -f "$state/fail-qr" ]; then
        printf '%s' 'invalid QR: appSecret=fake-secret' > "$5"
        printf attempted > "$state/qr-failed"
        exit 26
    fi
    cp "$state/source.png" "$5"
    printf '%s' 'not-a-qr-file token-must-not-leak' > unrelated-secret.txt
    printf '%s\n' 'qrcode appSecret=fake-secret device_code=device-code-value' >&2
    exit 0
fi
printf '%s\n' 'unexpected invocation appSecret=fake-secret device_code=device-code-value' >&2
exit 64
`

type larkCLIAuthFake struct {
	state   string
	qrBytes []byte
	qrURL   string
}

func newLarkCLIAuthFake(t *testing.T) larkCLIAuthFake {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("fake lark-cli is a POSIX shell script")
	}
	state := t.TempDir()
	bin := filepath.Join(state, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "lark-cli"), []byte(larkCLIAuthFakeScript), 0o700); err != nil {
		t.Fatal(err)
	}
	var qr bytes.Buffer
	if err := png.Encode(&qr, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "source.png"), qr.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LARK_TEST_STATE", state)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OPENCLAW_HOME", filepath.Join(state, "host-redirection-must-not-be-used"))
	t.Setenv("HERMES_HOME", filepath.Join(state, "host-redirection-must-not-be-used"))
	t.Setenv("LARK_CHANNEL", filepath.Join(state, "host-redirection-must-not-be-used"))
	return larkCLIAuthFake{
		state:   state,
		qrBytes: bytes.Clone(qr.Bytes()),
		qrURL:   "data:image/png;base64," + base64.StdEncoding.EncodeToString(qr.Bytes()),
	}
}

func (f larkCLIAuthFake) commandCount(t *testing.T, command string) int {
	t.Helper()
	return f.countPrefix(t, command+"|")
}

// loginCount counts authorization requests regardless of the scope list.
func (f larkCLIAuthFake) loginCount(t *testing.T) int {
	t.Helper()
	return f.countPrefix(t, "auth login ")
}

func (f larkCLIAuthFake) countPrefix(t *testing.T, prefix string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.state, "commands.log"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, prefix) {
			count++
		}
	}
	return count
}

func (f larkCLIAuthFake) qrLog(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.state, "qr.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLarkCLIAuthCompleteFlowSurvivesRPCsAndPersists(t *testing.T) {
	fake := newLarkCLIAuthFake(t)
	base := t.TempDir()
	conversations := filepath.Join(base, ".conversations")
	root42 := filepath.Join(conversations, "first-user-42")
	root43 := filepath.Join(conversations, "first-user-43")
	req42 := LarkCLIAuthRequest{Action: "connect", FlowID: "flow-user-42", UserID: 42}
	req43 := LarkCLIAuthRequest{Action: "connect", FlowID: "flow-user-43", UserID: 43}

	// The context belongs only to this RPC. Cancelling it immediately after
	// connect must not kill either config init or the later login poller.
	connectCtx, cancelConnect := context.WithCancel(context.Background())
	first, err := HandleLarkCLIAuth(connectCtx, root42, req42)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	assertLarkCLIAuthPublicResult(t, first)
	if first.Phase != "starting" && first.Phase != "awaiting_app_registration" {
		t.Fatalf("initial phase = %q, result=%+v", first.Phase, first)
	}
	if first.ExpiresAt == nil || time.Until(*first.ExpiresAt) > larkCLIAuthFlowLifetime || time.Until(*first.ExpiresAt) <= 0 {
		t.Fatalf("invalid flow deadline: %v", first.ExpiresAt)
	}
	otherUser, err := HandleLarkCLIAuth(context.Background(), root43, req43)
	if err != nil {
		t.Fatal(err)
	}
	assertLarkCLIAuthPublicResult(t, otherUser)

	// Repeated connect calls return the original snapshot even with different
	// roots/IDs and must not start additional config processes.
	for i := 0; i < 5; i++ {
		repeated, err := HandleLarkCLIAuth(context.Background(), filepath.Join(conversations, "repeat-"+strconv.Itoa(i)), LarkCLIAuthRequest{
			Action: "connect", FlowID: "different-retry-" + strconv.Itoa(i), UserID: 42,
		})
		if err != nil {
			t.Fatal(err)
		}
		assertLarkCLIAuthPublicResult(t, repeated)
		if repeated.FlowID != req42.FlowID {
			t.Fatalf("duplicate connect replaced flow: got %q want %q", repeated.FlowID, req42.FlowID)
		}
	}

	app42 := waitForLarkCLIAuth(t, root42, req42, func(result LarkCLIAuthResult) bool {
		return result.Phase == "awaiting_app_registration" && result.QRDataURL != ""
	})
	app43 := waitForLarkCLIAuth(t, root43, req43, func(result LarkCLIAuthResult) bool {
		return result.Phase == "awaiting_app_registration" && result.QRDataURL != ""
	})
	for _, app := range []LarkCLIAuthResult{app42, app43} {
		if app.UserCode != "APP-CODE-123" || app.VerificationURI != "https://open.feishu.cn/page/cli?user_code=APP-CODE-123" {
			t.Fatalf("bad app registration public data: %+v", app)
		}
		if app.QRDataURL != fake.qrURL {
			t.Fatalf("QR data does not contain exactly the fixed output PNG: %q", app.QRDataURL)
		}
	}
	if got := fake.commandCount(t, "config init --new"); got != 2 {
		t.Fatalf("config init count = %d, want one per isolated user", got)
	}
	assertLarkCLIAuthFileMissing(t, filepath.Join(root42, "ws", "flow-qr.png"))
	assertLarkCLIAuthFileMissing(t, filepath.Join(root43, "ws", "flow-qr.png"))

	canceled, err := HandleLarkCLIAuth(context.Background(), root43, LarkCLIAuthRequest{Action: "cancel", FlowID: req43.FlowID, UserID: 43})
	if err != nil {
		t.Fatal(err)
	}
	assertLarkCLIAuthPublicResult(t, canceled)
	if canceled.Phase != "cancelled" || canceled.FlowID != req43.FlowID {
		t.Fatalf("user 43 cancel result = %+v", canceled)
	}
	stillWaiting := waitForLarkCLIAuth(t, root42, req42, func(result LarkCLIAuthResult) bool {
		return result.Phase == "awaiting_app_registration"
	})
	if stillWaiting.UserCode != app42.UserCode {
		t.Fatalf("cancelling another user changed flow 42: %+v", stillWaiting)
	}

	if err := os.WriteFile(filepath.Join(fake.state, "allow-app"), []byte("continue"), 0o600); err != nil {
		t.Fatal(err)
	}
	authorized := waitForLarkCLIAuth(t, root42, req42, func(result LarkCLIAuthResult) bool {
		return result.Phase == "awaiting_user_authorization" && result.QRDataURL != ""
	})
	if authorized.FlowID != req42.FlowID || authorized.UserCode != "USER-CODE-456" ||
		authorized.VerificationURI != "https://open.feishu.cn/page/cli?user_code=USER-CODE-456" {
		t.Fatalf("device authorization did not update the same flow: %+v", authorized)
	}
	if authorized.VerificationURI == app42.VerificationURI || authorized.UserCode == app42.UserCode {
		t.Fatalf("second verification did not replace first: first=%+v second=%+v", app42, authorized)
	}
	if authorized.ExpiresAt == nil || time.Until(*authorized.ExpiresAt) > 10*time.Minute {
		t.Fatalf("device expiry was not applied: %v", authorized.ExpiresAt)
	}
	if got := fake.commandCount(t, "config init --new"); got != 2 {
		t.Fatalf("duplicate connect caused a new init: %d", got)
	}
	if got := fake.loginCount(t); got != 1 {
		t.Fatalf("auth login count = %d, want 1", got)
	}
	assertLarkCLIAuthFileMissing(t, filepath.Join(root42, "ws", "flow-qr.png"))

	// Multiple independent polling RPCs see the still-running background child.
	for i := 0; i < 3; i++ {
		polled, err := HandleLarkCLIAuth(context.Background(), root42, LarkCLIAuthRequest{Action: "status", FlowID: req42.FlowID, UserID: 42})
		if err != nil {
			t.Fatal(err)
		}
		assertLarkCLIAuthPublicResult(t, polled)
		if polled.Phase != "awaiting_user_authorization" || polled.UserCode != "USER-CODE-456" {
			t.Fatalf("background flow did not survive polling RPCs: %+v", polled)
		}
	}

	if err := os.WriteFile(filepath.Join(fake.state, "allow-user"), []byte("continue"), 0o600); err != nil {
		t.Fatal(err)
	}
	connected := waitForLarkCLIAuth(t, root42, req42, func(result LarkCLIAuthResult) bool {
		return result.Phase == "connected"
	})
	if !connected.Available || connected.Identity != "user" || connected.UserName != "Fixture User" || connected.Error != "" {
		t.Fatalf("unexpected connected public state: %+v", connected)
	}
	if connected.VerificationURI != "" || connected.UserCode != "" || connected.QRDataURL != "" {
		t.Fatalf("connected result retained private/intermediate flow data: %+v", connected)
	}

	// A new conversation root reuses only the central per-user prepared copy.
	shared42 := filepath.Join(conversations, ".lark-auth", "42", larkLoginConfigRel)
	data, err := os.ReadFile(shared42)
	if err != nil || !bytes.Contains(data, []byte(`"authenticated":true`)) {
		t.Fatalf("authenticated app was not written back: data=%q err=%v", data, err)
	}
	newRoot42 := filepath.Join(conversations, "new-status-user-42")
	persisted, err := HandleLarkCLIAuth(context.Background(), newRoot42, LarkCLIAuthRequest{Action: "status", FlowID: "status-after-success", UserID: 42})
	if err != nil {
		t.Fatal(err)
	}
	assertLarkCLIAuthPublicResult(t, persisted)
	if persisted.Phase != "connected" || !persisted.Available || persisted.Identity != "user" || persisted.UserName != "Fixture User" {
		t.Fatalf("persistent whoami state = %+v", persisted)
	}
	resumed, err := HandleLarkCLIAuth(context.Background(), newRoot42, LarkCLIAuthRequest{Action: "status", FlowID: "", UserID: 42})
	if err != nil || resumed.Phase != "connected" {
		t.Fatalf("status without flowId did not recover current state: %+v, %v", resumed, err)
	}
	if _, err := HandleLarkCLIAuth(context.Background(), newRoot42, LarkCLIAuthRequest{Action: "connect", FlowID: "", UserID: 42}); err == nil {
		t.Fatal("connect accepted an empty flowId")
	}
	tested, err := HandleLarkCLIAuth(context.Background(), newRoot42, LarkCLIAuthRequest{Action: "test", FlowID: "test-after-success", UserID: 42})
	if err != nil {
		t.Fatal(err)
	}
	assertLarkCLIAuthPublicResult(t, tested)
	if tested.Phase != "connected" || !tested.Available || tested.Identity != "user" {
		t.Fatalf("test whoami state = %+v", tested)
	}
	assertLarkCLIAuthFileMissing(t, filepath.Join(root42, "home", larkLoginConfigRel))
	assertLarkCLIAuthFileMissing(t, filepath.Join(newRoot42, "home", larkLoginConfigRel))

	// User 43 never receives user 42's completed config.
	newRoot43 := filepath.Join(conversations, "new-status-user-43")
	isolated, err := HandleLarkCLIAuth(context.Background(), newRoot43, LarkCLIAuthRequest{Action: "status", FlowID: "status-user-43", UserID: 43})
	if err != nil {
		t.Fatal(err)
	}
	assertLarkCLIAuthPublicResult(t, isolated)
	if isolated.Available || isolated.Phase == "connected" {
		t.Fatalf("user isolation leaked completed login: %+v", isolated)
	}
	shared43 := filepath.Join(conversations, ".lark-auth", "43", larkLoginConfigRel)
	assertLarkCLIAuthFileMissing(t, shared43)

	qrLog := fake.qrLog(t)
	for _, root := range []string{root42, root43} {
		if !strings.Contains(qrLog, "|"+filepath.Join(root, "ws")+"|"+filepath.Join(root, "home")+"|"+filepath.Join(root, "home", "tmp")) {
			t.Fatalf("QR command did not use relative output in %s/ws with isolated env:\n%s", root, qrLog)
		}
	}
	if strings.Count(qrLog, "USER-CODE-456") != 1 || strings.Count(qrLog, "APP-CODE-123") != 2 {
		t.Fatalf("unexpected QR invocations:\n%s", qrLog)
	}
}

// Reading a document must not ask the user for comment, write, move or delete
// scopes just because they live in the same Feishu domain.
func TestLarkCLIAuthRequestsOnlyReadScopes(t *testing.T) {
	t.Setenv("AGENTFLOW_LARK_CLI_SCOPES", "")
	args := larkCLIAuthLoginArgs()
	if strings.Join(args[:3], " ") != "auth login --scope" || args[4] != "--json" || len(args) != 5 {
		t.Fatalf("unexpected authorization args: %q", args)
	}
	scopes := strings.Fields(args[3])
	if strings.Join(scopes, " ") != strings.Join(larkCLIAuthReadScopes, " ") {
		t.Fatalf("scopes = %v", scopes)
	}
	for _, scope := range scopes {
		if !larkCLIAuthScopePattern.MatchString(scope) {
			t.Fatalf("scope %q is not a valid scope name", scope)
		}
		lower := strings.ToLower(scope)
		for _, forbidden := range []string{"write", "delete", "update", "create", "comment", "upload", "transfer", "copy", "export"} {
			if strings.Contains(lower, forbidden) {
				t.Fatalf("read-only authorization asked for %q", scope)
			}
		}
	}
}

func TestLarkCLIAuthScopeOverrideIgnoresInvalidEntries(t *testing.T) {
	t.Setenv("AGENTFLOW_LARK_CLI_SCOPES", "docx:document:readonly, wiki:node:read, notascope, ,")
	scopes := strings.Fields(larkCLIAuthLoginArgs()[3])
	if strings.Join(scopes, " ") != "docx:document:readonly wiki:node:read" {
		t.Fatalf("override scopes = %v", scopes)
	}
}

func TestLarkCLIAuthVerificationURLAcceptsRealDeviceFlow(t *testing.T) {
	got, code, ok := larkCLIAuthVerificationURL("https://accounts.feishu.cn/oauth/v1/device/verify?user_code=USER-CODE-456&from=cli", "")
	if !ok || code != "USER-CODE-456" || got != "https://accounts.feishu.cn/oauth/v1/device/verify?user_code=USER-CODE-456&from=cli" {
		t.Fatalf("real user authorization URL rejected: url=%q code=%q ok=%t", got, code, ok)
	}
	for _, raw := range []string{
		"https://accounts.feishu.cn.evil.example/oauth/v1/device/verify?user_code=USER-CODE-456",
		"https://accounts.feishu.cn/other?user_code=USER-CODE-456",
		"javascript:alert(1)",
	} {
		if _, _, ok := larkCLIAuthVerificationURL(raw, ""); ok {
			t.Fatalf("unsafe verification URL accepted: %q", raw)
		}
	}
}

func TestLarkCLIAuthExistingAppSkipsRegistration(t *testing.T) {
	fake := newLarkCLIAuthFake(t)
	conversations := filepath.Join(t.TempDir(), ".conversations")
	config := filepath.Join(conversations, ".lark-auth", "61", larkLoginConfigRel)
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(`{"appId":"existing-app","authenticated":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(conversations, "existing-app-root")
	request := LarkCLIAuthRequest{Action: "connect", FlowID: "existing-app-flow", UserID: 61}
	if _, err := HandleLarkCLIAuth(context.Background(), root, request); err != nil {
		t.Fatal(err)
	}
	waiting := waitForLarkCLIAuth(t, root, request, func(result LarkCLIAuthResult) bool {
		return result.Phase == "awaiting_user_authorization" && result.QRDataURL != ""
	})
	if waiting.UserCode != "USER-CODE-456" {
		t.Fatalf("existing app did not start device authorization: %+v", waiting)
	}
	if got := fake.commandCount(t, "config init --new"); got != 0 {
		t.Fatalf("existing app unexpectedly ran config init %d times", got)
	}
	if got := fake.loginCount(t); got != 1 {
		t.Fatalf("existing app auth login count = %d, want 1", got)
	}
	if err := os.WriteFile(filepath.Join(fake.state, "allow-user"), []byte("continue"), 0o600); err != nil {
		t.Fatal(err)
	}
	connected := waitForLarkCLIAuth(t, root, request, func(result LarkCLIAuthResult) bool {
		return result.Phase == "connected"
	})
	if !connected.Available || connected.Identity != "user" {
		t.Fatalf("existing app flow did not finish: %+v", connected)
	}
}

func TestLarkCLIAuthResetClearsStoredApplication(t *testing.T) {
	_ = newLarkCLIAuthFake(t)
	conversations := filepath.Join(t.TempDir(), ".conversations")
	config := filepath.Join(conversations, ".lark-auth", "81", larkLoginConfigRel)
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(`{"appId":"broken-app","authenticated":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(conversations, "reset-root")
	result, err := HandleLarkCLIAuth(context.Background(), root, LarkCLIAuthRequest{Action: "reset", UserID: 81})
	if err != nil {
		t.Fatal(err)
	}
	if result.Phase != "disconnected" {
		t.Fatalf("reset result = %+v", result)
	}
	if _, err := os.Stat(filepath.Dir(filepath.Dir(config))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stored application survived reset: %v", err)
	}
}

// A tenant that already owns the application must be able to authorize it
// instead of registering a new app that lacks its document scopes.
func TestLarkCLIAuthUsesExistingTenantApp(t *testing.T) {
	fake := newLarkCLIAuthFake(t)
	conversations := filepath.Join(t.TempDir(), ".conversations")
	root := filepath.Join(conversations, "tenant-app-root")
	const appID, appSecret = "cli_a1b2c3d4e5f6g7h8", "tenant-secret-value"
	request := LarkCLIAuthRequest{
		Action: "connect", FlowID: "tenant-app-flow", UserID: 71,
		AppID: appID, AppSecret: appSecret, Brand: "feishu",
	}
	started, err := HandleLarkCLIAuth(context.Background(), root, request)
	if err != nil {
		t.Fatal(err)
	}
	if started.FlowID != "tenant-app-flow" || started.Phase == "connected" {
		t.Fatalf("unexpected start: %+v", started)
	}
	waiting := waitForLarkCLIAuth(t, root, request, func(result LarkCLIAuthResult) bool {
		return result.Phase == "awaiting_user_authorization" && result.QRDataURL != ""
	})
	if waiting.UserCode != "USER-CODE-456" {
		t.Fatalf("tenant app did not reach user authorization: %+v", waiting)
	}
	if got := fake.commandCount(t, "config init --new"); got != 0 {
		t.Fatalf("tenant app registered a new app %d times", got)
	}
	received, err := os.ReadFile(filepath.Join(fake.state, "app-secret-received"))
	if err != nil || strings.TrimSpace(string(received)) != appSecret {
		t.Fatalf("app secret was not passed through stdin: %q %v", received, err)
	}
	commands, _ := os.ReadFile(filepath.Join(fake.state, "commands.log"))
	if strings.Contains(string(commands), appSecret) {
		t.Fatal("app secret reached the command line, where the process list exposes it")
	}
	if err := os.WriteFile(filepath.Join(fake.state, "allow-user"), []byte("continue"), 0o600); err != nil {
		t.Fatal(err)
	}
	connected := waitForLarkCLIAuth(t, root, request, func(result LarkCLIAuthResult) bool {
		return result.Phase == "connected"
	})
	if !connected.Available || connected.Identity != "user" {
		t.Fatalf("tenant app flow did not finish: %+v", connected)
	}
	stored, err := os.ReadFile(filepath.Join(conversations, ".lark-auth", "71", larkLoginConfigRel))
	if err != nil || !strings.Contains(string(stored), appID) {
		t.Fatalf("tenant app config was not persisted: %q %v", stored, err)
	}
}

// The panel must show why iteration failed instead of a bare "failed" state.
func TestLarkCLIAuthReportsCLIErrorClassification(t *testing.T) {
	fake := newLarkCLIAuthFake(t)
	conversations := filepath.Join(t.TempDir(), ".conversations")
	config := filepath.Join(conversations, ".lark-auth", "72", larkLoginConfigRel)
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(`{"appId":"existing-app","authenticated":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake.state, "fail-login-scope"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(conversations, "cli-error-root")
	request := LarkCLIAuthRequest{Action: "connect", FlowID: "cli-error-flow", UserID: 72}
	if _, err := HandleLarkCLIAuth(context.Background(), root, request); err != nil {
		t.Fatal(err)
	}
	failed := waitForLarkCLIAuth(t, root, request, func(result LarkCLIAuthResult) bool {
		return result.Phase == "failed"
	})
	if !strings.Contains(failed.Error, "missing_scope") {
		t.Fatalf("failure did not carry the CLI classification: %q", failed.Error)
	}
	if strings.Contains(failed.Error, "https://") || strings.Contains(failed.Error, "example.com") {
		t.Fatalf("failure leaked a URL: %q", failed.Error)
	}
	if strings.Contains(failed.Error, "fake-secret") {
		t.Fatalf("failure leaked a secret: %q", failed.Error)
	}
}

func TestLarkCLIAuthFailureRetainsNoOutputAndRetryGetsNewFlow(t *testing.T) {
	fake := newLarkCLIAuthFake(t)
	root := filepath.Join(t.TempDir(), ".conversations", "failure-root")
	if err := os.WriteFile(filepath.Join(fake.state, "fail-config"), []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	request := LarkCLIAuthRequest{Action: "connect", FlowID: "failed-flow", UserID: 51}
	if _, err := HandleLarkCLIAuth(context.Background(), root, request); err != nil {
		t.Fatal(err)
	}
	failed := waitForLarkCLIAuth(t, root, request, func(result LarkCLIAuthResult) bool {
		return result.Phase == "failed"
	})
	if failed.Error != "lark-cli app initialization failed" || failed.Available {
		t.Fatalf("failure was not mapped to a generic phase: %+v", failed)
	}
	if err := os.Remove(filepath.Join(fake.state, "fail-config")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake.state, "fail-qr"), []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	retryRequest := LarkCLIAuthRequest{Action: "connect", FlowID: "retry-flow", UserID: 51}
	retryRoot := filepath.Join(filepath.Dir(root), "retry-root")
	retry, err := HandleLarkCLIAuth(context.Background(), retryRoot, retryRequest)
	if err != nil {
		t.Fatal(err)
	}
	assertLarkCLIAuthPublicResult(t, retry)
	if retry.FlowID == failed.FlowID || retry.FlowID != retryRequest.FlowID {
		t.Fatalf("retry did not create a new flow: failed=%+v retry=%+v", failed, retry)
	}
	retryWaiting := waitForLarkCLIAuth(t, retryRoot, retryRequest, func(result LarkCLIAuthResult) bool {
		_, markerErr := os.Stat(filepath.Join(fake.state, "qr-failed"))
		_, qrErr := os.Lstat(filepath.Join(retryRoot, "ws", "flow-qr.png"))
		return result.Phase == "awaiting_app_registration" && result.VerificationURI != "" && result.QRDataURL == "" &&
			markerErr == nil && errors.Is(qrErr, os.ErrNotExist)
	})
	if retryWaiting.UserCode != "APP-CODE-123" || retryWaiting.VerificationURI == "" {
		t.Fatalf("QR failure hid the public registration data: %+v", retryWaiting)
	}
	if got := fake.commandCount(t, "config init --new"); got != 2 {
		t.Fatalf("retry did not start exactly one replacement init: %d", got)
	}
	canceled, err := HandleLarkCLIAuth(context.Background(), retryRoot, LarkCLIAuthRequest{Action: "cancel", FlowID: retryRequest.FlowID, UserID: retryRequest.UserID})
	if err != nil {
		t.Fatal(err)
	}
	assertLarkCLIAuthPublicResult(t, canceled)
	if canceled.Phase != "cancelled" {
		t.Fatalf("cleanup cancel result = %+v", canceled)
	}
}

func TestLarkCLIAuthRejectsInvalidRequests(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".conversations", "root")
	badFlows := []string{"", ".", "..", "../escape", "nested/id", `nested\\id`, "contains space", strings.Repeat("a", 129)}
	for _, flowID := range badFlows {
		t.Run(fmt.Sprintf("flow_%q", flowID), func(t *testing.T) {
			if _, err := HandleLarkCLIAuth(context.Background(), root, LarkCLIAuthRequest{Action: "connect", FlowID: flowID, UserID: 1}); err == nil {
				t.Fatalf("unsafe flowId %q was accepted", flowID)
			}
		})
	}
	for _, userID := range []int64{0, -1} {
		if _, err := HandleLarkCLIAuth(context.Background(), root, LarkCLIAuthRequest{Action: "connect", FlowID: "valid-flow", UserID: userID}); err == nil {
			t.Fatalf("invalid user ID %d was accepted", userID)
		}
	}
	if _, err := HandleLarkCLIAuth(context.Background(), root, LarkCLIAuthRequest{Action: "unknown", FlowID: "valid-flow", UserID: 1}); err == nil {
		t.Fatal("unknown action was accepted")
	}
	if _, err := HandleLarkCLIAuth(context.Background(), "", LarkCLIAuthRequest{Action: "connect", FlowID: "valid-flow", UserID: 1}); err == nil {
		t.Fatal("empty root was accepted")
	}
}

func waitForLarkCLIAuth(t *testing.T, root string, request LarkCLIAuthRequest, ready func(LarkCLIAuthResult) bool) LarkCLIAuthResult {
	t.Helper()
	request.Action = "status"
	deadline := time.Now().Add(12 * time.Second)
	var last LarkCLIAuthResult
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		result, err := HandleLarkCLIAuth(ctx, root, request)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		assertLarkCLIAuthPublicResult(t, result)
		last = result
		if ready(result) {
			return result
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for lark-cli auth phase; last=%+v", last)
	return LarkCLIAuthResult{}
}

func assertLarkCLIAuthPublicResult(t *testing.T, result LarkCLIAuthResult) {
	t.Helper()
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	plain := fmt.Sprintf("%+v", result)
	for _, forbidden := range []string{"device_code", "device-code-value", "appSecret", "app_secret", "fake-secret", "token-must-not-leak", "access_token"} {
		if bytes.Contains(encoded, []byte(forbidden)) || strings.Contains(plain, forbidden) {
			t.Fatalf("private CLI output leaked through result %s / %s", encoded, plain)
		}
	}
	if result.QRDataURL != "" && !strings.HasPrefix(result.QRDataURL, "data:image/png;base64,") {
		t.Fatalf("unexpected QR data URL: %q", result.QRDataURL)
	}
}

func assertLarkCLIAuthFileMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be absent: %v", path, err)
	}
}
