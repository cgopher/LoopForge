package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestConversationLarkLoginPersistsAcrossNewConversations(t *testing.T) {
	host := t.TempDir()
	t.Setenv("HOME", host)
	config := []byte(`{"currentProfile":"fixture-user"}`)
	tokenName := "cli_fixture_ou_fixture.enc"
	writeLarkFixture(t, host, goruntime.GOOS, "config.json", config)
	writeLarkFixture(t, host, goruntime.GOOS, tokenName, []byte("token-after-scan"))
	writeLarkFixture(t, host, goruntime.GOOS, "master.key.file", []byte("fixture-master-key"))

	base := t.TempDir()
	firstRoot := filepath.Join(base, "conversations", "first")
	login := &ConversationLarkLogin{UserID: 42, ImportHost: true}
	cleanupFirst, err := prepareConversationLarkLogin(context.Background(), firstRoot, login, false)
	if err != nil {
		t.Fatal(err)
	}
	storageRel := larkLoginStorageRel(goruntime.GOOS)
	firstToken := filepath.Join(firstRoot, "home", storageRel, tokenName)
	if data, err := os.ReadFile(firstToken); err != nil || string(data) != "token-after-scan" {
		t.Fatalf("first conversation did not inherit host login: data=%q err=%v", data, err)
	}
	if err := os.WriteFile(firstToken, []byte("token-after-refresh"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cleanupFirst(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(firstToken); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary token was not cleaned: %v", err)
	}

	secondRoot := filepath.Join(base, "conversations", "second")
	cleanupSecond, err := prepareConversationLarkLogin(context.Background(), secondRoot, login, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupSecond()
	if data, err := os.ReadFile(filepath.Join(secondRoot, "home", storageRel, tokenName)); err != nil || string(data) != "token-after-refresh" {
		t.Fatalf("new conversation did not reuse refreshed login: data=%q err=%v", data, err)
	}

	otherRoot := filepath.Join(base, "conversations", "other-user")
	cleanupOther, err := prepareConversationLarkLogin(context.Background(), otherRoot, &ConversationLarkLogin{UserID: 43}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupOther()
	if _, err := os.Stat(filepath.Join(otherRoot, "home", storageRel, tokenName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("another user received the host token: %v", err)
	}
}

func TestConversationLarkLoginThroughProcessPool(t *testing.T) {
	host := t.TempDir()
	t.Setenv("HOME", host)
	writeLarkFixture(t, host, goruntime.GOOS, "config.json", []byte(`{"currentProfile":"fixture"}`))
	writeLarkFixture(t, host, goruntime.GOOS, "token.enc", []byte("token-after-scan"))
	base := t.TempDir()
	pool := &ConversationProcessPool{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	login := &ConversationLarkLogin{UserID: 42, ImportHost: true}
	tokenArg := filepath.Join(larkLoginStorageRel(goruntime.GOOS), "token.enc")
	run := func(root, script string) string {
		t.Helper()
		started, err := pool.Handle(ctx, root, "", nil, ConversationProcessRequest{Operation: "start", Command: &ConversationCommand{
			Argv: []string{"sh", "-c", script, "lark-test", tokenArg}, Provider: "codebuddy", LarkLogin: login,
		}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		output := conversationPoll(t, pool, ctx, root, started.ID)
		if _, err := pool.Handle(ctx, root, "", nil, ConversationProcessRequest{Operation: "stop", ID: started.ID}, nil); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(output)
	}
	firstRoot := filepath.Join(base, "conversations", "first")
	firstScript := `set -eu; path="$HOME/$1"; test "$(cat "$path")" = token-after-scan; printf token-after-refresh > "$path"; printf first-ok`
	if got := run(firstRoot, firstScript); got != "first-ok" {
		t.Fatalf("first conversation output = %q", got)
	}
	secondRoot := filepath.Join(base, "conversations", "second")
	secondScript := `set -eu; path="$HOME/$1"; test "$(cat "$path")" = token-after-refresh; printf second-ok`
	if got := run(secondRoot, secondScript); got != "second-ok" {
		t.Fatalf("second conversation output = %q", got)
	}
}

func TestConversationLarkLoginWithRealCLI(t *testing.T) {
	binary := os.Getenv("AGENTFLOW_LARK_CLI_LIVE_TEST")
	if binary == "" {
		t.Skip("set AGENTFLOW_LARK_CLI_LIVE_TEST to the lark-cli binary for an opt-in host-login check")
	}
	base := t.TempDir()
	pool := &ConversationProcessPool{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	login := &ConversationLarkLogin{UserID: 42, ImportHost: true}
	check := `set -eu; "$1" whoami | python3 -c 'import json,sys; d=json.load(sys.stdin); print("available="+str(d.get("available")).lower()+",identity="+str(d.get("identity")))'`
	for _, name := range []string{"first", "second"} {
		root := filepath.Join(base, "conversations", name)
		started, err := pool.Handle(ctx, root, "", nil, ConversationProcessRequest{Operation: "start", Command: &ConversationCommand{
			Argv: []string{"sh", "-c", check, "lark-test", binary}, Provider: "codebuddy", LarkLogin: login,
			Environment: map[string]string{"LARKSUITE_CLI_NO_UPDATE_NOTIFIER": "1", "LARKSUITE_CLI_NO_SKILLS_NOTIFIER": "1", "LARKSUITE_CLI_REMOTE_META": "off"},
		}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		output := conversationPoll(t, pool, ctx, root, started.ID)
		if _, err := pool.Handle(ctx, root, "", nil, ConversationProcessRequest{Operation: "stop", ID: started.ID}, nil); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(output); got != "available=true,identity=user" {
			t.Fatalf("%s conversation could not reuse lark-cli login: %s", name, got)
		}
	}
}

func TestConversationLarkLoginDoesNotOverwriteNewerSharedState(t *testing.T) {
	host := t.TempDir()
	t.Setenv("HOME", host)
	base := t.TempDir()
	login := &ConversationLarkLogin{UserID: 42}
	firstRoot := filepath.Join(base, "conversations", "first")
	cleanupFirst, err := prepareConversationLarkLogin(context.Background(), firstRoot, login, false)
	if err != nil {
		t.Fatal(err)
	}
	storageRel := larkLoginStorageRel(goruntime.GOOS)
	tokenName := "cli_fixture_ou_fixture.enc"
	if err := os.MkdirAll(filepath.Dir(filepath.Join(firstRoot, "home", storageRel, tokenName)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(firstRoot, "home", storageRel, tokenName), []byte("stale-refresh"), 0o600); err != nil {
		t.Fatal(err)
	}
	sharedToken := filepath.Join(base, "conversations", ".lark-auth", strconv.FormatInt(login.UserID, 10), "storage", tokenName)
	if err := os.MkdirAll(filepath.Dir(sharedToken), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedToken, []byte("newer-login"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cleanupFirst(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(sharedToken); err != nil || string(data) != "newer-login" {
		t.Fatalf("stale conversation replaced newer shared state: data=%q err=%v", data, err)
	}
}

// The encrypted store layout differs per platform; a store seeded elsewhere
// must still be read and then staged in the running platform's layout.
func TestLarkLoginCrossPlatformLayout(t *testing.T) {
	if got := larkLoginStorageRel("linux"); got != filepath.Join(".local", "share", "lark-cli") {
		t.Fatalf("linux storage = %q", got)
	}
	if got := larkLoginKeyFileName("linux"); got != "master.key" {
		t.Fatalf("linux master key = %q", got)
	}
	if got := larkLoginKeyFileName("darwin"); got != "master.key.file" {
		t.Fatalf("darwin master key = %q", got)
	}
	// A macOS-layout store is readable and its key is canonicalised, so staging
	// can write the Linux file name the container's lark-cli expects.
	base := t.TempDir()
	mac := filepath.Join(base, "Library", "Application Support", "lark-cli")
	if err := os.MkdirAll(mac, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"appsecret_cli_x.enc": "appsecret-bytes",
		"cli_x_ou_y.enc":      "token-bytes",
		"master.key.file":     "master-key-bytes",
	} {
		if err := os.WriteFile(filepath.Join(mac, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state, err := readLarkLoginState(base, larkLoginConfigRel, larkLoginStorageRels("linux")...)
	if err != nil {
		t.Fatal(err)
	}
	if string(state[filepath.Join(larkLoginStoreRel, "master.key")]) != "master-key-bytes" {
		t.Fatalf("macOS master key was not canonicalised: %v", keysOf(state))
	}
	if string(state[filepath.Join(larkLoginStoreRel, "cli_x_ou_y.enc")]) != "token-bytes" {
		t.Fatalf("macOS user token was not read: %v", keysOf(state))
	}
	target := larkLoginTargetRel(filepath.Join(larkLoginStoreRel, "master.key"), larkLoginStorageRel("linux"), "linux")
	want := filepath.Join("home", ".local", "share", "lark-cli", "master.key")
	if target != want {
		t.Fatalf("linux staging target = %q, want %q", target, want)
	}
}

func keysOf(state map[string][]byte) []string {
	out := make([]string, 0, len(state))
	for key := range state {
		out = append(out, key)
	}
	return out
}

func writeLarkFixture(t *testing.T, home, goos, name string, data []byte) {
	t.Helper()
	rel := filepath.Join(".lark-cli", name)
	if name != "config.json" {
		rel = filepath.Join(larkLoginStorageRel(goos), name)
	}
	path := filepath.Join(home, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
