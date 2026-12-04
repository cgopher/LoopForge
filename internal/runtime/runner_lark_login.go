package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// DefaultConversationStoreRoot is where conversations keep their per-user
// lark-cli stores when the platform executes work itself (cloud mode). It
// mirrors the assistant session layout so one authorization serves both
// conversations and LOOP nodes on this host.
func DefaultConversationStoreRoot() string {
	if override := strings.TrimSpace(os.Getenv("AGENTFLOW_CONVERSATION_DIR")); override != "" {
		return filepath.Join(override, "conversations")
	}
	if override := strings.TrimSpace(os.Getenv("AGENTFLOW_ASSISTANT_SESSION_DIR")); override != "" {
		return filepath.Join(override, "conversations")
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		home = os.TempDir()
	}
	return filepath.Join(home, ".agentflow", "assistant", "conversations")
}

// PrepareRunnerLarkLogin stages the responsible platform user's lark-cli
// authorization into a LOOP node workspace and points lark-cli at it.
//
// A LOOP node runs with a private HOME that has no lark-cli state, so without
// this step `lark-cli` reports not_configured even when the same user's
// conversations can read documents. The staged copy lives under the
// workspace's .agentflow directory (excluded from checkpoints), is removed
// when the node finishes, and refreshed tokens are written back to the user's
// persistent store.
// workspace is the host path of the task workspace; sandboxWorkspace is that
// same directory as the launched process sees it (a Docker sandbox mounts the
// workspace at /workspace, so host paths do not exist inside it).
func PrepareRunnerLarkLogin(workspace, sandboxWorkspace, storeRoot string, userID int64, importHost bool) (map[string]string, func() error, error) {
	if userID <= 0 || strings.TrimSpace(workspace) == "" || strings.TrimSpace(storeRoot) == "" {
		return nil, nil, nil
	}
	if strings.TrimSpace(sandboxWorkspace) == "" {
		sandboxWorkspace = workspace
	}
	shared := filepath.Join(storeRoot, ".lark-auth", strconv.FormatInt(userID, 10))
	ctx, cancel := context.WithTimeout(context.Background(), larkLoginLockTime)
	defer cancel()
	unlock, err := lockConversationLarkLogin(ctx, shared)
	if err != nil {
		return nil, nil, err
	}
	staged, err := stageRunnerLarkLogin(workspace, sandboxWorkspace, shared, userID, importHost)
	unlockErr := unlock()
	if err != nil || unlockErr != nil {
		return nil, nil, errors.Join(err, unlockErr)
	}
	if staged == nil {
		// Nothing authorized for this user yet: leave the environment untouched
		// so lark-cli keeps reporting its own not_configured state.
		return nil, nil, nil
	}
	return staged.env, staged.finish, nil
}

type runnerLarkLogin struct {
	stage     string
	configDir string
	dataDir   string
	before    map[string][]byte
	env       map[string]string
	finish    func() error
}

func stageRunnerLarkLogin(workspace, sandboxWorkspace, shared string, userID int64, importHost bool) (*runnerLarkLogin, error) {
	if _, err := initializeLarkLoginStore(shared, importHost); err != nil {
		return nil, err
	}
	before, err := readLarkLoginState(shared, larkLoginConfigRel, larkLoginStoreRel)
	if err != nil || len(before) == 0 {
		return nil, err
	}
	stage := filepath.Join(workspace, ".agentflow", "lark-auth", strconv.FormatInt(userID, 10))
	configDir := filepath.Join(stage, "config")
	dataDir := filepath.Join(stage, "data")
	credsDir := filepath.Join(dataDir, "lark-cli")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(credsDir, 0o700); err != nil {
		return nil, err
	}
	for central, data := range before {
		var target string
		if central == larkLoginConfigRel {
			target = filepath.Join(configDir, "config.json")
		} else {
			name := filepath.Base(central)
			if larkLoginIsKeyFile(name) {
				name = larkLoginKeyFileName(runtime.GOOS)
			}
			target = filepath.Join(credsDir, name)
		}
		if err := os.WriteFile(target, data, 0o600); err != nil {
			return nil, err
		}
	}
	// Env paths must be the ones the process can see, not host paths.
	relStage, err := filepath.Rel(workspace, stage)
	if err != nil {
		return nil, err
	}
	envStage := filepath.Join(sandboxWorkspace, relStage)
	login := &runnerLarkLogin{stage: stage, configDir: configDir, dataDir: dataDir, before: before}
	login.env = map[string]string{
		"LARKSUITE_CLI_CONFIG_DIR": filepath.ToSlash(filepath.Join(envStage, "config")),
		"LARKSUITE_CLI_DATA_DIR":   filepath.ToSlash(filepath.Join(envStage, "data")),
		"LARKSUITE_CLI_LOG_DIR":    filepath.ToSlash(filepath.Join(envStage, "logs")),
		"LARKSUITE_CLI_PROFILE":    "",
		"XDG_CONFIG_HOME":          filepath.ToSlash(filepath.Join(envStage, "xdg-config")),
	}
	// Agent workspace markers would redirect lark-cli to a subdirectory and
	// make it miss the staged copy.
	for _, key := range []string{
		"OPENCLAW_CLI", "OPENCLAW_HOME", "OPENCLAW_STATE_DIR", "OPENCLAW_CONFIG_PATH",
		"OPENCLAW_SERVICE_MARKER", "OPENCLAW_SERVICE_VERSION", "OPENCLAW_GATEWAY_PORT", "OPENCLAW_SHELL",
		"HERMES_HOME", "HERMES_QUIET", "HERMES_EXEC_ASK", "HERMES_GATEWAY_TOKEN", "HERMES_SESSION_KEY",
		"LARK_CHANNEL",
	} {
		login.env[key] = ""
	}
	login.finish = func() error { return login.flush(shared) }
	return login, nil
}

// flush writes refreshed credentials back to the user's store. It only
// replaces a credential whose stored bytes are still what this node started
// with, so a concurrent refresh from another node or conversation wins.
func (l *runnerLarkLogin) flush(shared string) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), larkLoginLockTime)
	defer cancel()
	unlock, lockErr := lockConversationLarkLogin(ctx, shared)
	if lockErr != nil {
		return lockErr
	}
	defer func() { err = errors.Join(err, unlock()) }()
	defer func() { err = errors.Join(err, os.RemoveAll(l.stage)) }()

	current, readErr := readStagedRunnerLarkLogin(l.configDir, l.dataDir)
	if readErr != nil {
		return readErr
	}
	stored, storeErr := readLarkLoginState(shared, larkLoginConfigRel, larkLoginStoreRel)
	if storeErr != nil {
		return storeErr
	}
	keys := map[string]bool{}
	for central := range l.before {
		keys[central] = true
	}
	for central := range current {
		keys[central] = true
	}
	for central := range keys {
		local, localExists := current[central]
		if larkLoginVersionEqual(l.before, current, central) {
			continue
		}
		if !larkLoginVersionEqual(l.before, stored, central) {
			continue
		}
		if localExists {
			err = errors.Join(err, writeLarkLoginFile(shared, central, local))
		} else {
			err = errors.Join(err, removeLarkLoginFile(shared, central))
		}
	}
	return err
}

// readStagedRunnerLarkLogin reads the node's copy in the same canonical shape
// the persistent store uses.
func readStagedRunnerLarkLogin(configDir, dataDir string) (map[string][]byte, error) {
	state := map[string][]byte{}
	if data, err := os.ReadFile(filepath.Join(configDir, "config.json")); err == nil {
		state[larkLoginConfigRel] = data
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "lark-cli"))
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !larkLoginIsKeyFile(name) && !strings.HasSuffix(name, ".enc") {
			continue
		}
		if larkLoginIsKeyFile(name) {
			name = "master.key"
		}
		data, err := os.ReadFile(filepath.Join(dataDir, "lark-cli", entry.Name()))
		if err != nil {
			return nil, err
		}
		state[filepath.Join(larkLoginStoreRel, name)] = data
	}
	return state, nil
}
