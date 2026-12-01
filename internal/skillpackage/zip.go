package skillpackage

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"

	"agentflow/internal/domain"
)

const (
	maxArchiveBytes   int64 = 64 << 20
	maxArchiveEntries       = 20000
	maxPreviewBytes   int64 = domain.SkillTotalMaxBytes
)

type archiveEntry struct {
	name string
	key  string
	file *zip.File
	dir  bool
}

type skillArchive struct {
	files     []archiveEntry // lexicographic order; no directories or metadata
	manifests map[string]int
	fallback  string
}

// InspectZIP validates archive paths and candidate limits and reads SKILL.md
// metadata. Other file contents (including their CRCs) are verified on Import.
// Exactly one common top-level wrapper is removed. An explicit path is relative
// to that normalized root; an empty path lists all candidates.
func InspectZIP(raw []byte, filename string, selectedPath string) (Preview, error) {
	selected, err := selectionPath(selectedPath)
	if err != nil {
		return Preview{}, err
	}
	filename = safeFilename(filename)
	archive, err := openArchive(context.Background(), raw, "")
	if err != nil {
		return Preview{}, err
	}
	if archive.fallback == "" {
		archive.fallback = filenameStem(filename)
	}
	return archive.inspect(context.Background(), selected, Source{Kind: "zip", Filename: filename})
}

// ImportZIP returns the complete selected skill subtree in memory. Files are
// never extracted or executed. With no path, exactly one candidate must exist.
func ImportZIP(raw []byte, filename string, selectedPath string) (Package, error) {
	selected, err := selectionPath(selectedPath)
	if err != nil {
		return Package{}, err
	}
	filename = safeFilename(filename)
	archive, err := openArchive(context.Background(), raw, "")
	if err != nil {
		return Package{}, err
	}
	if archive.fallback == "" {
		archive.fallback = filenameStem(filename)
	}
	return archive.importSelected(context.Background(), selected, Source{Kind: "zip", Filename: filename})
}

func openArchive(ctx context.Context, raw []byte, fallback string) (*skillArchive, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxArchiveBytes {
		return nil, fmt.Errorf("ZIP 压缩包超过 64 MiB 限制")
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("无法读取 ZIP 压缩包：%w", err)
	}
	if len(reader.File) > maxArchiveEntries {
		return nil, fmt.Errorf("ZIP 压缩包条目超过 %d 个", maxArchiveEntries)
	}
	entries := make([]archiveEntry, 0, len(reader.File))
	for _, file := range reader.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		mode := file.Mode()
		if mode.Type() != 0 && mode.Type() != fs.ModeDir {
			return nil, fmt.Errorf("ZIP 不允许符号链接、设备或其他特殊文件：%q", file.Name)
		}
		if file.Flags&(1|0x40|0x2000) != 0 {
			return nil, fmt.Errorf("ZIP 不支持加密条目：%q", file.Name)
		}
		if file.Method != zip.Store && file.Method != zip.Deflate {
			return nil, fmt.Errorf("ZIP 条目压缩格式不受支持：%q", file.Name)
		}
		dir := mode.IsDir() || strings.HasSuffix(file.Name, "/")
		if dir && file.UncompressedSize64 != 0 {
			return nil, fmt.Errorf("ZIP 目录条目不能携带文件内容：%q", file.Name)
		}
		// A single conventional ./ prefix is accepted, never arbitrary cleaning.
		name := strings.TrimPrefix(file.Name, "./")
		if dir {
			name = strings.TrimSuffix(name, "/")
		}
		if name == "" && file.Name == "./" && dir {
			continue
		}
		if err := validatePath(name); err != nil {
			return nil, fmt.Errorf("ZIP 条目路径 %q 无效：%w", file.Name, err)
		}
		// Validate paths/types even for metadata, then ignore it for package
		// selection, common-wrapper detection, and package byte/file limits.
		if isMacMetadata(name) {
			continue
		}
		entries = append(entries, archiveEntry{name: name, key: foldPath(name), file: file, dir: dir})
	}
	if err := validateArchiveCollisions(entries); err != nil {
		return nil, err
	}
	files := make([]archiveEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.dir {
			files = append(files, entry)
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("ZIP 中没有技能文件（需要 SKILL.md）")
	}
	if wrapper, _, ok := strings.Cut(files[0].name, "/"); ok {
		prefix := wrapper + "/"
		common := true
		for _, entry := range files {
			if !strings.HasPrefix(entry.name, prefix) {
				common = false
				break
			}
		}
		if common {
			for i := range files {
				files[i].name = strings.TrimPrefix(files[i].name, prefix)
			}
			if fallback == "" {
				fallback = wrapper
			}
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	archive := &skillArchive{files: files, manifests: make(map[string]int), fallback: fallback}
	for i, entry := range files {
		if path.Base(entry.name) == "SKILL.md" {
			archive.manifests[path.Dir(entry.name)] = i
		}
	}
	if len(archive.manifests) == 0 {
		return nil, fmt.Errorf("ZIP 中未找到有效的 SKILL.md（文件名区分大小写）")
	}
	return archive, nil
}

func validateArchiveCollisions(entries []archiveEntry) error {
	// Component-wise ordering keeps a directory and all descendants adjacent.
	// This avoids an unbounded map of every possible implicit parent path.
	sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
	for i := 1; i < len(entries); i++ {
		previous, current := entries[i-1], entries[i]
		if previous.key == current.key {
			return fmt.Errorf("ZIP 存在重复路径或大小写冲突：%q 与 %q", previous.name, current.name)
		}
		if !previous.dir && strings.HasPrefix(current.key, previous.key+"\x00") {
			return fmt.Errorf("ZIP 文件和目录路径冲突：%q 与 %q", previous.name, current.name)
		}
		left, right := strings.Split(previous.name, "/"), strings.Split(current.name, "/")
		for j := 0; j < len(left) && j < len(right); j++ {
			if !strings.EqualFold(left[j], right[j]) {
				break
			}
			if left[j] != right[j] {
				return fmt.Errorf("ZIP 目录大小写冲突：%q 与 %q", previous.name, current.name)
			}
		}
	}
	return nil
}

func (a *skillArchive) inspect(ctx context.Context, selected string, source Source) (Preview, error) {
	roots := make([]string, 0, len(a.manifests))
	if selected != "" {
		if _, ok := a.manifests[selected]; !ok {
			return Preview{}, fmt.Errorf("所选目录 %q 中没有 SKILL.md；path 应指向包含该文件的目录", selected)
		}
		roots = append(roots, selected)
	} else {
		for root := range a.manifests {
			roots = append(roots, root)
		}
		sort.Strings(roots)
	}
	preview := Preview{Source: source, Candidates: make([]Candidate, 0, len(roots))}
	var manifestBytes int64
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return Preview{}, err
		}
		candidate, err := a.describe(root)
		if err != nil {
			return Preview{}, err
		}
		manifest := a.files[a.manifests[root]]
		if manifest.file.UncompressedSize64 > uint64(maxPreviewBytes-manifestBytes) {
			return Preview{}, fmt.Errorf("预览的 SKILL.md 总量超过 64 MiB；请指定一个技能目录 path")
		}
		content, err := readArchiveFile(ctx, manifest)
		if err != nil {
			return Preview{}, err
		}
		manifestBytes += int64(len(content))
		fallback := a.fallback
		if root != "." {
			fallback = path.Base(root)
		}
		candidate.Name, candidate.Description, err = skillMetadata(content, fallback)
		if err != nil {
			return Preview{}, fmt.Errorf("技能目录 %q：%w", root, err)
		}
		candidate.SuggestedID = suggestedID(candidate.Name, fallback)
		preview.Candidates = append(preview.Candidates, candidate)
	}
	if len(preview.Candidates) == 1 {
		preview.Source.Path = preview.Candidates[0].Path
	}
	return preview, nil
}

func (a *skillArchive) describe(root string) (Candidate, error) {
	files := a.subtree(root)
	if len(files) > domain.SkillMaxFileCount {
		return Candidate{}, fmt.Errorf("技能目录 %q 的文件数超过 %d 个", root, domain.SkillMaxFileCount)
	}
	candidate := Candidate{Path: root, FileCount: len(files), Files: make([]FileInfo, 0, len(files))}
	for _, entry := range files {
		size := entry.file.UncompressedSize64
		if size > uint64(domain.SkillFileMaxBytes) {
			return Candidate{}, fmt.Errorf("技能文件 %q 超过 10 MiB 限制", entry.name)
		}
		if size > uint64(domain.SkillTotalMaxBytes-candidate.TotalBytes) {
			return Candidate{}, fmt.Errorf("技能目录 %q 的文件总量超过 64 MiB 限制", root)
		}
		candidate.TotalBytes += int64(size)
		candidate.Files = append(candidate.Files, FileInfo{
			Path: relativeToRoot(entry.name, root), Size: int64(size),
			Mode: domain.NormalizeSkillFileMode(uint32(entry.file.Mode().Perm())),
		})
	}
	return candidate, nil
}

func (a *skillArchive) subtree(root string) []archiveEntry {
	if root == "." {
		return a.files
	}
	prefix := root + "/"
	start := sort.Search(len(a.files), func(i int) bool { return a.files[i].name >= prefix })
	end := start
	for end < len(a.files) && strings.HasPrefix(a.files[end].name, prefix) {
		end++
	}
	return a.files[start:end]
}

func (a *skillArchive) importSelected(ctx context.Context, selected string, source Source) (Package, error) {
	preview, err := a.inspect(ctx, selected, source)
	if err != nil {
		return Package{}, err
	}
	if len(preview.Candidates) != 1 {
		return Package{}, &SelectionError{Candidates: preview.Candidates}
	}
	candidate := preview.Candidates[0]
	pkg := Package{Candidate: candidate, Source: preview.Source, Files: make([]File, 0, candidate.FileCount)}
	var total int64
	for _, entry := range a.subtree(candidate.Path) {
		content, err := readArchiveFile(ctx, entry)
		if err != nil {
			return Package{}, err
		}
		total += int64(len(content))
		if total > domain.SkillTotalMaxBytes {
			return Package{}, fmt.Errorf("技能文件实际解压总量超过 64 MiB 限制")
		}
		pkg.Files = append(pkg.Files, File{
			Path: relativeToRoot(entry.name, candidate.Path), Content: content,
			Mode: domain.NormalizeSkillFileMode(uint32(entry.file.Mode().Perm())),
		})
	}
	return pkg, nil
}

func relativeToRoot(name, root string) string {
	if root == "." {
		return name
	}
	return strings.TrimPrefix(name, root+"/")
}

func readArchiveFile(ctx context.Context, entry archiveEntry) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if entry.file.UncompressedSize64 > uint64(domain.SkillFileMaxBytes) {
		return nil, fmt.Errorf("技能文件 %q 超过 10 MiB 限制", entry.name)
	}
	reader, err := entry.file.Open()
	if err != nil {
		return nil, fmt.Errorf("无法打开 ZIP 文件 %q：%w", entry.name, err)
	}
	defer reader.Close()
	content, err := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, reader: reader}, domain.SkillFileMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("无法解压或校验 ZIP 文件 %q：%w", entry.name, err)
	}
	if int64(len(content)) > domain.SkillFileMaxBytes || uint64(len(content)) != entry.file.UncompressedSize64 {
		return nil, fmt.Errorf("ZIP 文件 %q 的实际大小超过限制或与声明不符", entry.name)
	}
	return content, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
