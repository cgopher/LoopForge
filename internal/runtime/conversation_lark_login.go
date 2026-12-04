package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"
)

// ConversationLarkLogin scopes the machine-local lark-cli state to the current
// platform user. Host import is enabled only for the execution machine owner.
type ConversationLarkLogin struct {
	UserID     int64 `json:"userId"`
	ImportHost bool  `json:"importHost,omitempty"`
}

const (
	larkLoginConfigRel = ".lark-cli/config.json"
	larkLoginStoreRel  = "storage"
	larkLoginLockTime  = 15 * time.Second
	larkLoginMaxFiles  = 128
)

type conversationLarkLoginLease struct {
	root     string
	shared   string
	storeRel string
	before   map[string][]byte
	staged   map[string][]byte
}

// larkLoginStorageRel is where lark-cli keeps encrypted credentials on goos.
// macOS uses Application Support with a "master.key.file"; Linux uses the XDG
// data directory with a plain "master.key". Getting this wrong imports a
// readable config.json but no usable secret or token.
func larkLoginStorageRel(goos string) string {
	if goos == "darwin" {
		return filepath.Join("Library", "Application Support", "lark-cli")
	}
	return filepath.Join(".local", "share", "lark-cli")
}

// larkLoginKeyFileName is the master key file name lark-cli reads on goos.
func larkLoginKeyFileName(goos string) string {
	if goos == "darwin" {
		return "master.key.file"
	}
	return "master.key"
}

// larkLoginStorageRels lists the layouts we read from: the running platform's
// own layout first, then the others so a store seeded elsewhere still works.
func larkLoginStorageRels(goos string) []string {
	primary := larkLoginStorageRel(goos)
	out := []string{primary}
	for _, rel := range []string{
		filepath.Join("Library", "Application Support", "lark-cli"),
		filepath.Join(".local", "share", "lark-cli"),
		filepath.Join(".config", "lark-cli"),
	} {
		if rel != primary {
			out = append(out, rel)
		}
	}
	return out
}

// larkLoginIsKeyFile reports whether name is a master key file in any layout.
func larkLoginIsKeyFile(name string) bool {
	return name == "master.key" || name == "master.key.file"
}

func conversationLarkLoginEnvironment(root string) map[string]string {
	env := map[string]string{
		"LARKSUITE_CLI_CONFIG_DIR": filepath.Join(root, "home", ".lark-cli"),
		"LARKSUITE_CLI_LOG_DIR":    filepath.Join(root, "home", ".lark-cli", "logs"),
		"LARKSUITE_CLI_PROFILE":    "",
		"XDG_CONFIG_HOME":          filepath.Join(root, "home", ".config"),
	}
	// Agent-specific workspaces otherwise redirect config and refresh locks to
	// openclaw/hermes/lark-channel subdirectories instead of this staged copy.
	for _, key := range []string{
		"OPENCLAW_CLI", "OPENCLAW_HOME", "OPENCLAW_STATE_DIR", "OPENCLAW_CONFIG_PATH",
		"OPENCLAW_SERVICE_MARKER", "OPENCLAW_SERVICE_VERSION", "OPENCLAW_GATEWAY_PORT", "OPENCLAW_SHELL",
		"HERMES_HOME", "HERMES_QUIET", "HERMES_EXEC_ASK", "HERMES_GATEWAY_TOKEN", "HERMES_SESSION_KEY",
		"LARK_CHANNEL",
	} {
		env[key] = ""
	}
	return env
}

// prepareConversationLarkLogin imports the machine owner's original login at
// most once, then carries only the current platform user's state between
// conversations. The shared state and source HOME never enter the sandbox.
func prepareConversationLarkLogin(ctx context.Context, root string, login *ConversationLarkLogin, docker bool) (func() error, error) {
	if login == nil {
		return nil, nil
	}
	if login.UserID <= 0 {
		return nil, fmt.Errorf("invalid lark-cli login user")
	}
	shared := filepath.Join(filepath.Dir(root), ".lark-auth", strconv.FormatInt(login.UserID, 10))
	storeRel := larkLoginStorageRel(goruntime.GOOS)
	if docker {
		storeRel = larkLoginStorageRel("linux")
	}
	lease := &conversationLarkLoginLease{root: root, shared: shared, storeRel: storeRel}
	unlock, err := lockConversationLarkLogin(ctx, shared)
	if err != nil {
		return nil, err
	}
	err = func() error {
		if err := os.MkdirAll(filepath.Join(root, "home"), 0o700); err != nil {
			return err
		}
		if _, err := initializeLarkLoginStore(shared, login.ImportHost); err != nil {
			return err
		}
		// Store existence, not config presence, prevents importing a logout again.
		before, err := readLarkLoginState(shared, larkLoginConfigRel, larkLoginStoreRel)
		if err != nil {
			return err
		}
		var localRels []string
		for _, rel := range larkLoginStorageRels(goruntime.GOOS) {
			localRels = append(localRels, filepath.Join("home", rel))
		}
		current, err := readLarkLoginState(root, filepath.Join("home", larkLoginConfigRel), localRels...)
		if err != nil {
			return err
		}
		// Everything below is keyed by the canonical store name, so the shared
		// store, the staged copy and the write-back comparison agree even when
		// the staged layout differs from the shared one.
		staged := map[string][]byte{}
		for central, data := range before {
			staged[central] = bytes.Clone(data)
		}
		for central := range current {
			if _, keep := staged[central]; !keep {
				if err := removeLarkLoginFile(root, larkLoginTargetRel(central, storeRel, goruntime.GOOS)); err != nil {
					return err
				}
			}
		}
		for central, data := range staged {
			if old, ok := current[central]; ok && bytes.Equal(old, data) {
				continue
			}
			if err := writeLarkLoginFile(root, larkLoginTargetRel(central, storeRel, goruntime.GOOS), data); err != nil {
				return err
			}
		}
		lease.before = before
		lease.staged = staged
		return nil
	}()
	unlockErr := unlock()
	if err != nil || unlockErr != nil {
		return nil, errors.Join(err, unlockErr, cleanupConversationLarkLoginFiles(root, storeRel))
	}
	var finished bool
	return func() error {
		if finished {
			return nil
		}
		finished = true
		return lease.finish()
	}, nil
}

func initializeLarkLoginStore(shared string, importHost bool) (fresh bool, err error) {
	info, err := os.Lstat(shared)
	fresh = errors.Is(err, fs.ErrNotExist)
	if err != nil && !fresh {
		return false, err
	}
	if err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return false, fmt.Errorf("invalid lark-cli login store")
	}
	if !fresh {
		return false, nil
	}
	if err := os.MkdirAll(shared, 0o700); err != nil {
		return false, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(shared))
		}
	}()
	if !importHost {
		return true, nil
	}
	host, err := os.UserHomeDir()
	if err != nil || host == "" {
		return true, err
	}
	state, err := readLarkLoginState(host, larkLoginConfigRel, larkLoginStorageRels(goruntime.GOOS)...)
	if err != nil {
		return true, err
	}
	for source, data := range state {
		if err := writeLarkLoginFile(shared, larkLoginCentralRel(source), data); err != nil {
			return true, err
		}
	}
	return true, nil
}

func lockConversationLarkLogin(ctx context.Context, shared string) (func() error, error) {
	if err := os.MkdirAll(filepath.Dir(shared), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(shared+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flockExclusive(ctx, file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() error { return unlockFile(file) }, nil
}

func (l *conversationLarkLoginLease) finish() (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), larkLoginLockTime)
	defer cancel()
	unlock, err := lockConversationLarkLogin(ctx, l.shared)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	var stagedRels []string
	for _, rel := range larkLoginStorageRels(goruntime.GOOS) {
		stagedRels = append(stagedRels, filepath.Join("home", rel))
	}
	current, readErr := readLarkLoginState(l.root, filepath.Join("home", larkLoginConfigRel), stagedRels...)
	shared, sharedErr := readLarkLoginState(l.shared, larkLoginConfigRel, larkLoginStoreRel)
	if readErr == nil && sharedErr == nil {
		centralPaths := map[string]bool{}
		for central := range l.before {
			centralPaths[central] = true
		}
		for central := range current {
			// current is already keyed canonically.
			centralPaths[central] = true
		}
		for central := range centralPaths {
			local, localExists := current[central]
			if larkLoginVersionEqual(l.staged, current, central) {
				continue
			}
			if !larkLoginVersionEqual(l.before, shared, central) {
				// A different conversation refreshed or replaced this state first.
				continue
			}
			if localExists {
				err = errors.Join(err, writeLarkLoginFile(l.shared, central, local))
			} else {
				err = errors.Join(err, removeLarkLoginFile(l.shared, central))
			}
		}
	} else {
		err = errors.Join(err, readErr, sharedErr)
	}
	// Never leave a reusable token behind in an individual conversation, even
	// if writeback failed. The next turn can retry from shared state.
	for central := range current {
		err = errors.Join(err, removeLarkLoginFile(l.root, larkLoginTargetRel(central, l.storeRel, goruntime.GOOS)))
	}
	for central := range l.staged {
		err = errors.Join(err, removeLarkLoginFile(l.root, larkLoginTargetRel(central, l.storeRel, goruntime.GOOS)))
	}
	return err
}

func readLarkLoginState(base, configRel string, storageRels ...string) (map[string][]byte, error) {
	state := map[string][]byte{}
	root, err := os.OpenRoot(base)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if data, err := readLarkLoginFile(root, filepath.ToSlash(configRel)); err == nil {
		// The config always keys canonically: the shared store and the staged
		// copy live at different paths but hold the same file.
		state[larkLoginConfigRel] = data
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, storageRel := range storageRels {
		info, err := root.Lstat(filepath.ToSlash(storageRel))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("invalid lark-cli token directory")
		}
		dir, err := root.Open(filepath.ToSlash(storageRel))
		if err != nil {
			return nil, err
		}
		entries, readErr := dir.ReadDir(-1)
		closeErr := dir.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		for _, entry := range entries {
			name := entry.Name()
			if !larkLoginIsKeyFile(name) && !strings.HasSuffix(name, ".enc") {
				continue
			}
			if entry.IsDir() {
				continue
			}
			// One canonical name per credential, regardless of the layout it
			// was read from, so staging rewrites it for the running platform.
			canonical := name
			if larkLoginIsKeyFile(name) {
				canonical = "master.key"
			}
			key := filepath.Join(larkLoginStoreRel, canonical)
			if _, ok := state[key]; ok {
				continue
			}
			rel := filepath.Join(storageRel, name)
			data, err := readLarkLoginFile(root, filepath.ToSlash(rel))
			if err != nil {
				return nil, err
			}
			state[key] = data
			if len(state) > larkLoginMaxFiles {
				return nil, fmt.Errorf("too many lark-cli credential files")
			}
		}
	}
	return state, nil
}

func writeLarkLoginFile(base, rel string, data []byte) error {
	path := filepath.Join(base, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeManagedFile(base, path, data, 0o600)
}

func removeLarkLoginFile(base, rel string) error {
	root, local, err := openWorkspacePath(base, filepath.Join(base, rel))
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(filepath.ToSlash(local))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("invalid lark-cli credential file")
	}
	if err := root.Remove(filepath.ToSlash(local)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func cleanupConversationLarkLoginFiles(root, storeRel string) error {
	var cleanupRels []string
	for _, rel := range larkLoginStorageRels(goruntime.GOOS) {
		cleanupRels = append(cleanupRels, filepath.Join("home", rel))
	}
	current, err := readLarkLoginState(root, filepath.Join("home", larkLoginConfigRel), cleanupRels...)
	for target := range current {
		err = errors.Join(err, removeLarkLoginFile(root, target))
	}
	return err
}

func larkLoginCentralRel(source string) string {
	if source == larkLoginConfigRel {
		return larkLoginConfigRel
	}
	base := filepath.Base(source)
	if larkLoginIsKeyFile(base) {
		base = "master.key"
	}
	return filepath.Join(larkLoginStoreRel, base)
}

func larkLoginTargetRel(central, storeRel, goos string) string {
	if central == larkLoginConfigRel {
		return filepath.Join("home", larkLoginConfigRel)
	}
	base := filepath.Base(central)
	if larkLoginIsKeyFile(base) {
		base = larkLoginKeyFileName(goos)
	}
	return filepath.Join("home", storeRel, base)
}

func larkLoginVersionEqual(before, current map[string][]byte, key string) bool {
	previous, beforeExists := before[key]
	value, currentExists := current[key]
	return beforeExists == currentExists && (!beforeExists || bytes.Equal(previous, value))
}

// Lark token and master-key files are encrypted binary data, unlike the JSON
// login files used by model CLIs.
func readLarkLoginFile(dir *os.Root, name string) ([]byte, error) {
	const maxSize = 1 << 20
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil, fmt.Errorf("invalid lark-cli credential file")
	}
	file, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSize {
		return nil, fmt.Errorf("lark-cli credential file is too large")
	}
	return data, nil
}
