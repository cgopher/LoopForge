package web

import (
	"os/exec"
	"testing"
)

func TestLarkCLIAuthSetupPage(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "lark_cli_auth_test.js", "app/lark-cli-auth.js").CombinedOutput(); err != nil {
		t.Fatalf("cloud lark-cli setup UI: %v\n%s", err, out)
	}
}
