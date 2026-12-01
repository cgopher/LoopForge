package skillpackage

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSkillMetadata(t *testing.T) {
	tests := []struct {
		name      string
		content   string
		fallback  string
		wantName  string
		wantDesc  string
		wantError bool
	}{
		{name: "ordinary", content: "---\nname: Example Skill\ndescription: Useful instructions\n---\n# Body", wantName: "Example Skill", wantDesc: "Useful instructions"},
		{name: "quoted", content: "---\nname: 'A: skill'\ndescription: \"Unicode \\u4e2d\\u6587\"\n---\nBody", wantName: "A: skill", wantDesc: "Unicode 中文"},
		{name: "folded", content: "---\nname: Folded\ndescription: >-\n  First line\n  second line\nmetadata:\n  author: Someone\n  labels: [safe, ordinary]\n---\nBody", wantName: "Folded", wantDesc: "First line second line"},
		{name: "literal", content: "---\nname: Literal\ndescription: |\n  First line\n  second line\n---\nBody", wantName: "Literal", wantDesc: "First line\nsecond line"},
		{name: "bom-crlf", content: "\ufeff---\r\nname: 中文技能\r\ndescription: 中文说明\r\n---\r\n正文", wantName: "中文技能", wantDesc: "中文说明"},
		{name: "end-marker", content: "---\nname: End marker\n...\nBody", wantName: "End marker"},
		{name: "no-frontmatter", content: "# Instructions\nText", fallback: "directory-name", wantName: "directory-name"},
		{name: "empty-frontmatter", content: "---\n---\nBody", fallback: "directory-name", wantName: "directory-name"},
		{name: "comments-only", content: "---\n# comment\n---\nBody", fallback: "directory-name", wantName: "directory-name"},
		{name: "missing-name", content: "---\ndescription: Description\n---\nBody", fallback: "directory-name", wantName: "directory-name", wantDesc: "Description"},
		{name: "empty-name", content: "---\nname: ''\n---\nBody", fallback: "directory-name", wantName: "directory-name"},
		{name: "empty-fallback", content: "# Instructions", wantName: "Imported skill"},
		{name: "fallback-truncated", content: "# Instructions", fallback: strings.Repeat("中", 110), wantName: strings.Repeat("中", 100)},
		{name: "frontmatter-only", content: "---\nname: Metadata only\n---", wantName: "Metadata only"},
		{name: "empty", content: " \r\n\t", wantError: true},
		{name: "invalid-utf8", content: "# Instructions\xff", wantError: true},
		{name: "binary-nul", content: "# Instructions\x00", wantError: true},
		{name: "binary-escape", content: "# Instructions\x1b[1m", wantError: true},
		{name: "unclosed", content: "---\nname: Incomplete", wantError: true},
		{name: "invalid-yaml", content: "---\nname: [\n---\nBody", wantError: true},
		{name: "duplicate", content: "---\nname: First\nname: Second\n---\nBody", wantError: true},
		{name: "duplicate-unknown", content: "---\nname: Name\nmetadata:\n  key: First\n  key: Second\n---\nBody", wantError: true},
		{name: "name-number", content: "---\nname: 123\n---\nBody", wantError: true},
		{name: "name-bool", content: "---\nname: true\n---\nBody", wantError: true},
		{name: "name-null", content: "---\nname: null\n---\nBody", wantError: true},
		{name: "name-array", content: "---\nname: [one, two]\n---\nBody", wantError: true},
		{name: "desc-object", content: "---\ndescription: {key: value}\n---\nBody", wantError: true},
		{name: "root-array", content: "---\n- name\n- description\n---\nBody", wantError: true},
		{name: "nonstring-key", content: "---\n123: ignored\n---\nBody", wantError: true},
		{name: "anchor", content: "---\nname: &name Name\ndescription: *name\n---\nBody", wantError: true},
		{name: "unknown-anchor", content: "---\nname: Name\nmetadata: &anchor [x]\n---\nBody", wantError: true},
		{name: "tag", content: "---\nname: !!str Name\n---\nBody", wantError: true},
		{name: "merge", content: "---\n<<: {name: Name}\n---\nBody", wantError: true},
		{name: "directive", content: "---\n%YAML 1.2\nname: Name\n---\nBody", wantError: true},
		{name: "escaped-control", content: "---\nname: \"Bad\\u0000name\"\n---\nBody", wantError: true},
		{name: "multiline-name", content: "---\nname: |\n  First\n  Second\n---\nBody", wantError: true},
		{name: "name-limit", content: "---\nname: " + strings.Repeat("中", 101) + "\n---\nBody", wantError: true},
		{name: "description-limit", content: "---\ndescription: " + strings.Repeat("中", 4001) + "\n---\nBody", wantError: true},
		{name: "frontmatter-limit", content: "---\n# " + strings.Repeat("a", maxFrontmatterBytes) + "\n---\nBody", wantError: true},
		{name: "flow-depth", content: "---\nmetadata: " + strings.Repeat("[", maxFrontmatterDepth+1) + "x" + strings.Repeat("]", maxFrontmatterDepth+1) + "\n---\nBody", wantError: true},
		{name: "token-limit", content: "---\nmetadata: [" + strings.Repeat("x, ", maxFrontmatterTokens) + "x]\n---\nBody", wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, desc, err := skillMetadata([]byte(tt.content), tt.fallback)
			if tt.wantError {
				if err == nil {
					t.Fatalf("expected rejection, got name=%q desc=%q", name, desc)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if name != tt.wantName || desc != tt.wantDesc {
				t.Fatalf("metadata=(%q,%q), want (%q,%q)", name, desc, tt.wantName, tt.wantDesc)
			}
		})
	}
}

func TestMetadataBoundaryLengthsAndNestedDepth(t *testing.T) {
	content := "---\nname: " + strings.Repeat("中", 100) + "\ndescription: " + strings.Repeat("文", 4000) + "\n---\nBody"
	name, description, err := skillMetadata([]byte(content), "fallback")
	if err != nil || utf8.RuneCountInString(name) != 100 || utf8.RuneCountInString(description) != 4000 {
		t.Fatalf("valid rune limits rejected: %v", err)
	}
	var nested strings.Builder
	nested.WriteString("---\n")
	for i := 0; i < maxFrontmatterDepth+2; i++ {
		nested.WriteString(strings.Repeat("  ", i) + "key:\n")
	}
	nested.WriteString(strings.Repeat("  ", maxFrontmatterDepth+2) + "value: text\n---\nBody")
	if _, _, err := skillMetadata([]byte(nested.String()), "fallback"); err == nil {
		t.Fatal("deep block YAML was not rejected before parsing")
	}
}

func TestSuggestedID(t *testing.T) {
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	for _, pair := range [][2]string{
		{"Example Skill", "dir"}, {"中文技能", "directory-name"}, {"中文技能", "目录"},
		{"---", "///"}, {"A.b_C!?", "dir"}, {strings.Repeat("a", 100), "dir"},
		{"9 Lives", "dir"}, {"", ""}, {"😀", "😀"},
	} {
		id := suggestedID(pair[0], pair[1])
		if !valid.MatchString(id) || strings.HasSuffix(id, "-") {
			t.Fatalf("unsafe or empty ID %q for %#v", id, pair)
		}
	}
	if got := suggestedID("中文", "目录"); got != "imported-skill" {
		t.Fatalf("Unicode fallback=%q", got)
	}
	if got := suggestedID("Example Skill", "dir"); got != "example-skill" {
		t.Fatalf("ASCII slug=%q", got)
	}
}
