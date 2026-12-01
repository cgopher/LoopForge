package skillpackage

import (
	"bytes"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/lexer"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"
)

const (
	maxFrontmatterBytes  = 64 << 10
	maxFrontmatterTokens = 4096
	maxFrontmatterDepth  = 32
	maxNameRunes         = 100
	maxDescriptionRunes  = 4000
)

func skillMetadata(content []byte, fallback string) (name, description string, err error) {
	if !utf8.Valid(content) {
		return "", "", fmt.Errorf("SKILL.md 必须是有效 UTF-8 文本")
	}
	text := strings.TrimPrefix(string(content), "\ufeff")
	if strings.TrimSpace(text) == "" {
		return "", "", fmt.Errorf("SKILL.md 不能为空")
	}
	if !validMetadataText(text, true) {
		return "", "", fmt.Errorf("SKILL.md 不能包含二进制控制字符")
	}
	first, remainder, _ := strings.Cut(text, "\n")
	if strings.TrimSuffix(first, "\r") == "---" {
		var header string
		closed := false
		for offset := 0; offset <= len(remainder); {
			tail := remainder[offset:]
			line, _, hasNewline := strings.Cut(tail, "\n")
			if strings.TrimSuffix(line, "\r") == "---" || strings.TrimSuffix(line, "\r") == "..." {
				header = remainder[:offset]
				closed = true
				break
			}
			if offset+len(line) > maxFrontmatterBytes {
				return "", "", fmt.Errorf("SKILL.md YAML frontmatter 超过 64 KiB")
			}
			if !hasNewline {
				break
			}
			offset += len(line) + 1
		}
		if !closed {
			return "", "", fmt.Errorf("SKILL.md YAML frontmatter 缺少结束分隔符")
		}
		if len(header) > maxFrontmatterBytes {
			return "", "", fmt.Errorf("SKILL.md YAML frontmatter 超过 64 KiB")
		}
		name, description, err = parseFrontmatter(header)
		if err != nil {
			return "", "", err
		}
	}
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if name == "" {
		name = truncateRunes(strings.TrimSpace(fallback), maxNameRunes)
		if name == "" {
			name = "Imported skill"
		}
	}
	if utf8.RuneCountInString(name) > maxNameRunes || !validMetadataText(name, false) {
		return "", "", fmt.Errorf("SKILL.md name 必须是最多 100 个字符的单行文本")
	}
	if utf8.RuneCountInString(description) > maxDescriptionRunes || !validMetadataText(description, true) {
		return "", "", fmt.Errorf("SKILL.md description 必须是最多 4000 个字符的文本")
	}
	return name, description, nil
}

// Parse syntax without decoding arbitrary YAML objects. Anchors, aliases,
// directives, merge keys and tags are deliberately unsupported: metadata never
// needs object construction or alias expansion. Unknown ordinary metadata is
// allowed and preserved verbatim in SKILL.md.
func parseFrontmatter(header string) (name, description string, err error) {
	if strings.TrimSpace(header) == "" {
		return "", "", nil
	}
	tokens := lexer.Tokenize(header)
	if len(tokens) > maxFrontmatterTokens {
		return "", "", fmt.Errorf("SKILL.md YAML frontmatter 过于复杂")
	}
	depth := 0
	for _, tk := range tokens {
		switch tk.Type {
		case token.AnchorType, token.AliasType, token.TagType, token.DirectiveType, token.MergeKeyType:
			return "", "", fmt.Errorf("SKILL.md YAML frontmatter 不支持锚点、别名、标签或指令")
		case token.MappingStartType, token.SequenceStartType:
			depth++
		case token.MappingEndType, token.SequenceEndType:
			depth--
		}
		if depth > maxFrontmatterDepth || (tk.Position != nil && tk.Position.IndentLevel+depth > maxFrontmatterDepth) {
			return "", "", fmt.Errorf("SKILL.md YAML frontmatter 嵌套过深")
		}
	}
	parsed, parseErr := parser.Parse(tokens, 0)
	if parseErr != nil {
		// Do not echo an attacker-controlled frontmatter block into API errors.
		return "", "", fmt.Errorf("SKILL.md YAML frontmatter 格式无效")
	}
	if len(parsed.Docs) == 0 {
		return "", "", nil // comments only
	}
	if len(parsed.Docs) != 1 {
		return "", "", fmt.Errorf("SKILL.md frontmatter 只能包含一个 YAML 对象")
	}
	if parsed.Docs[0].Body == nil {
		return "", "", nil
	}
	mapping, ok := parsed.Docs[0].Body.(ast.MapNode)
	if !ok {
		return "", "", fmt.Errorf("SKILL.md frontmatter 必须是 YAML 对象")
	}
	iter := mapping.MapRange()
	for iter.Next() {
		key, ok := iter.Key().(*ast.StringNode)
		if !ok {
			return "", "", fmt.Errorf("SKILL.md frontmatter 的字段名必须是字符串")
		}
		if key.Value != "name" && key.Value != "description" {
			continue
		}
		var value string
		switch node := iter.Value().(type) {
		case *ast.StringNode:
			value = node.Value
		case *ast.LiteralNode:
			if node.Value != nil {
				value = node.Value.Value
			}
		default:
			return "", "", fmt.Errorf("SKILL.md %s 必须是字符串", key.Value)
		}
		if key.Value == "name" {
			name = value
		} else {
			description = value
		}
	}
	return name, description, nil
}

func validMetadataText(value string, multiline bool) bool {
	for _, r := range value {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\r' || r == '\t')) {
			return false
		}
	}
	return true
}

func suggestedID(name, fallback string) string {
	for _, value := range []string{name, fallback} {
		var out bytes.Buffer
		for _, r := range strings.ToLower(value) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				out.WriteByte(byte(r))
			} else if out.Len() > 0 && out.Bytes()[out.Len()-1] != '-' {
				out.WriteByte('-')
			}
			if out.Len() >= 64 {
				break
			}
		}
		if id := strings.Trim(out.String(), "-"); id != "" {
			return id
		}
	}
	return "imported-skill"
}
