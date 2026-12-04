package repo

import (
	"strings"
	"testing"
)

func TestGenericDockerSandboxBundlesLarkCLI(t *testing.T) {
	profile := GenericDockerSandbox()
	if profile.Dockerfile == nil {
		t.Fatal("generic Docker profile has no Dockerfile")
	}
	for _, want := range []string{"ARG LARK_CLI_PACKAGE=@larksuite/cli@1.0.85", `"${LARK_CLI_PACKAGE}"`, "lark-cli --version"} {
		if !strings.Contains(profile.Dockerfile.Content, want) {
			t.Fatalf("generic Docker sandbox must install and verify lark-cli: missing %q", want)
		}
	}
}
