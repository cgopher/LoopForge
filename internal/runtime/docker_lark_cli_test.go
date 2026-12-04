package runtime

import (
	"os"
	"strings"
	"testing"
)

func TestDockerfileBundlesLarkCLI(t *testing.T) {
	data, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ARG LARK_CLI_PACKAGE=@larksuite/cli@1.0.85", `"$LARK_CLI_PACKAGE"`, "lark-cli --version"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("platform image must install and verify lark-cli: missing %q", want)
		}
		if !strings.Contains(IsolatedDockerfile, want) {
			t.Fatalf("isolated runtime image must install and verify lark-cli: missing %q", want)
		}
	}
}

// The DeepSeek Harness CLI runs its own bash tool behind a read-only sandbox on
// Linux and refuses to run at all when no backend exists. A platform image
// without bubblewrap makes every such command fail inside platform mode.
func TestDockerfileBundlesBubblewrap(t *testing.T) {
	data, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "ripgrep bubblewrap") || !strings.Contains(string(data), "bwrap --version") {
		t.Fatal("platform image must install and verify bubblewrap for the CLI read-only sandbox")
	}
}
