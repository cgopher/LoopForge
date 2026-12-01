package skillpackage

import (
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"agentflow/internal/domain"
)

const maxPathBytes = 4096

// validatePath rejects traversal in the ORIGINAL path. Cleaning first would
// silently turn a/../SKILL.md into an apparently safe name. The same canonical
// slash-only paths are safe to pass to the catalog and later materialize on
// either Unix or Windows.
func validatePath(name string) error {
	if name == "" || len(name) > maxPathBytes || !utf8.ValidString(name) {
		return fmt.Errorf("路径为空、过长或不是有效 UTF-8")
	}
	if strings.ContainsAny(name, "\\:") || strings.HasPrefix(name, "/") {
		return fmt.Errorf("路径必须是使用 / 分隔的相对路径")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("路径不能包含控制字符")
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") {
			return fmt.Errorf("路径不能包含空段、.、.. 或首尾空白/末尾点")
		}
		// Windows device names are special even when followed by an extension.
		base, _, _ := strings.Cut(part, ".")
		upper := strings.ToUpper(base)
		if upper == "CON" || upper == "PRN" || upper == "AUX" || upper == "NUL" ||
			(len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) && upper[3] >= '1' && upper[3] <= '9') {
			return fmt.Errorf("路径不能使用系统保留文件名")
		}
	}
	return domain.ValidateRelativeFilePath(name)
}

// selectionPath treats only an empty value as "choose automatically". A lone
// dot selects the root explicitly. A single trailing slash is harmless on a
// user-selected directory, but traversal and redundant separators are not.
func selectionPath(value string) (string, error) {
	if value == "" || value == "." {
		return value, nil
	}
	value = strings.TrimSuffix(value, "/")
	if err := validatePath(value); err != nil {
		return "", fmt.Errorf("技能目录 path 无效：%w", err)
	}
	return value, nil
}

func isMacMetadata(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if part == "__MACOSX" || part == ".DS_Store" || strings.HasPrefix(part, "._") {
			return true
		}
	}
	return false
}

// foldPath uses Unicode simple case folding, not just ToLower (which misses
// collisions such as sigma/final-sigma). NUL separators sort a directory before
// all its descendants, even when a sibling starts with punctuation.
func foldPath(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' {
			return 0
		}
		min := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < min {
				min = next
			}
		}
		return min
	}, name)
}

func safeFilename(filename string) string {
	filename = path.Base(strings.ReplaceAll(filename, "\\", "/"))
	if filename == "." || filename == "/" || filename == "" || !utf8.ValidString(filename) {
		return "skill.zip"
	}
	for _, r := range filename {
		if unicode.IsControl(r) {
			return "skill.zip"
		}
	}
	return truncateRunes(strings.TrimSpace(filename), 255)
}

func filenameStem(filename string) string {
	return strings.TrimSuffix(filename, path.Ext(filename))
}

func truncateRunes(value string, limit int) string {
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit])
}
