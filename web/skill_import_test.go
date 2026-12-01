package web

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// skillImportMarkup returns the assets view markup that owns the import entry.
func skillImportMarkup(t *testing.T) string {
	t.Helper()
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(html)
	start := strings.Index(page, `<section id="assetsView"`)
	if start < 0 {
		t.Fatal("index.html is missing #assetsView")
	}
	end := strings.Index(page[start:], "</section>")
	if end < 0 {
		t.Fatal("#assetsView is not closed")
	}
	return page[start : start+end]
}

func TestAssetsViewWiresSkillPackageImport(t *testing.T) {
	view := skillImportMarkup(t)
	for _, want := range []string{
		`id="importSkill"`,
		`aria-controls="skillImportModal"`,
		`id="skillImportModal"`,
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("#assetsView is missing %s", want)
		}
	}
	// A native modal owns focus and inertness; the entry starts hidden until a
	// writable project skill list is visible.
	modal := view[strings.Index(view, `id="skillImportModal"`):]
	if !strings.HasPrefix(modal, `id="skillImportModal" class="skill-import-modal"`) {
		t.Fatalf("the import host must render as a dialog panel: %s", modal[:120])
	}
	button := view[strings.Index(view, `id="importSkill"`):]
	if !strings.Contains(button[:strings.Index(button, ">")], "hidden") {
		t.Fatal("the import entry must stay hidden until a project skill list is shown")
	}

	page, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	assets := strings.Index(string(page), `/app/assets.js`)
	skillImport := strings.Index(string(page), `/app/skill-import.js`)
	start := strings.Index(string(page), `/app/start.js`)
	if assets < 0 || skillImport < 0 {
		t.Fatal("index.html must load /app/assets.js and /app/skill-import.js")
	}
	if skillImport < assets {
		t.Fatal("skill-import.js extends the assets view, so it loads after assets.js")
	}
	if start < 0 || skillImport > start {
		t.Fatal("page scripts load before /app/start.js")
	}

	css, err := os.ReadFile("app/assets-harness.css")
	if err != nil {
		t.Fatal(err)
	}
	sheet := string(css)
	for _, want := range []string{
		`#assetsView .skill-import-modal`,
		`#assetsView .skill-import-candidates`,
		`#assetsView .skill-import-files`,
		`#assetsView .skill-import-actions`,
	} {
		if !strings.Contains(sheet, want) {
			t.Fatalf("assets-harness.css is missing %s", want)
		}
	}
	// Every rule stays inside the assets view scope.
	for _, block := range strings.Split(sheet, "}") {
		selector := strings.TrimSpace(strings.SplitN(block, "{", 2)[0])
		if !strings.Contains(selector, "skill-import") {
			continue
		}
		for _, line := range strings.Split(selector, ",") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "/*") || strings.HasPrefix(line, "@media") {
				continue
			}
			if !strings.Contains(line, "#assetsView") && !strings.HasPrefix(line, "@") && !strings.Contains(line, "skill-import-modal :focus-visible") {
				t.Fatalf("skill import styles must stay scoped to #assetsView: %q", line)
			}
		}
	}
}

func TestSkillImportBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is required in CI")
		}
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "skill_import_test.js", "app/skill-import.js").CombinedOutput(); err != nil {
		t.Fatalf("skill_import_test.js failed: %v\n%s", err, out)
	}
}
