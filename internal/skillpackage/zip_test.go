package skillpackage

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

var fixtureManifest = []byte("---\nname: Example Skill\ndescription: Useful instructions.\n---\n# Instructions\nKeep every file intact.\n")

type zipFixtureFile struct {
	name string
	data []byte
	mode fs.FileMode
}

func fixtureZIP(t *testing.T, files ...zipFixtureFile) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, file := range files {
		header := &zip.FileHeader{Name: file.name, Method: zip.Store}
		mode := file.mode
		if mode == 0 {
			mode = 0o644
		}
		header.SetMode(mode)
		entry, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(file.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestZIPPreservesCompleteTreeAndPermissions(t *testing.T) {
	manifest := []byte("\ufeff---\r\nname: 中文技能\r\ndescription: 完整导入\r\n---\r\n# 正文\r\n")
	script := []byte("#!/bin/sh\nprintf 'inert fixture; never execute'\nexit 97\n")
	binary := []byte{0, 1, 2, 0xff, 0x80, 0x7f, '\n'}
	archive := fixtureZIP(t,
		zipFixtureFile{"bundle/", nil, fs.ModeDir | 0o755},
		zipFixtureFile{"bundle/SKILL.md", manifest, 0o640},
		zipFixtureFile{"bundle/scripts/run.sh", script, fs.ModeSetuid | fs.ModeSticky | 0o755},
		zipFixtureFile{"bundle/assets/icon.bin", binary, 0o600},
		zipFixtureFile{"bundle/references/guide.md", []byte("# Reference\n"), 0o644},
		zipFixtureFile{"bundle/docs/detail.txt", []byte("detail\r\n"), 0o644},
		zipFixtureFile{"bundle/.DS_Store", []byte("ignored"), 0o644},
		zipFixtureFile{"__MACOSX/._bundle", []byte("ignored"), 0o644},
		zipFixtureFile{"bundle/references/._guide.md", []byte("ignored"), 0o644},
	)
	before := bytes.Clone(archive)
	preview, err := InspectZIP(archive, `C:\uploads\bundle.zip`, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Candidates) != 1 || preview.Source.Path != "." || preview.Source.Kind != "zip" || preview.Source.Filename != "bundle.zip" {
		t.Fatalf("unexpected preview: %#v", preview)
	}
	candidate := preview.Candidates[0]
	if candidate.Name != "中文技能" || candidate.Description != "完整导入" || candidate.SuggestedID != "bundle" || candidate.FileCount != 5 {
		t.Fatalf("unexpected candidate: %#v", candidate)
	}
	pkg, err := ImportZIP(archive, "bundle.zip", ".")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]File{
		"SKILL.md":            {Path: "SKILL.md", Content: manifest, Mode: 0o640},
		"scripts/run.sh":      {Path: "scripts/run.sh", Content: script, Mode: 0o755},
		"assets/icon.bin":     {Path: "assets/icon.bin", Content: binary, Mode: 0o600},
		"references/guide.md": {Path: "references/guide.md", Content: []byte("# Reference\n"), Mode: 0o644},
		"docs/detail.txt":     {Path: "docs/detail.txt", Content: []byte("detail\r\n"), Mode: 0o644},
	}
	var total int64
	for i, file := range pkg.Files {
		expected, ok := want[file.Path]
		if !ok || !reflect.DeepEqual(file, expected) {
			t.Fatalf("unexpected file: %#v", file)
		}
		if file.Mode&^uint32(0o777) != 0 {
			t.Fatalf("special mode preserved: %#o", file.Mode)
		}
		if i > 0 && pkg.Files[i-1].Path >= file.Path {
			t.Fatal("files not in deterministic order")
		}
		total += int64(len(file.Content))
		delete(want, file.Path)
	}
	if len(want) != 0 || pkg.Candidate.TotalBytes != total || candidate.TotalBytes != total {
		t.Fatalf("missing content or wrong byte total: want=%v total=%d candidate=%#v", want, total, pkg.Candidate)
	}
	if !bytes.Equal(before, archive) {
		t.Fatal("import mutated the supplied ZIP")
	}
}

func TestZIPCandidateSelection(t *testing.T) {
	archive := fixtureZIP(t,
		zipFixtureFile{"repo/README.md", []byte("Repository"), 0},
		zipFixtureFile{"repo/skills/one/SKILL.md", fixtureManifest, 0},
		zipFixtureFile{"repo/skills/one/references/a.txt", []byte("one"), 0},
		zipFixtureFile{"repo/skills/two/SKILL.md", []byte("---\nname: Two\n---\nInstructions"), 0},
		zipFixtureFile{"repo/skills/two/scripts/run.sh", []byte("#!/bin/sh\nexit 97\n"), 0o755},
		zipFixtureFile{"repo/skills/two/assets/data.bin", []byte{0, 0xff}, 0},
	)
	preview, err := InspectZIP(archive, "repo.zip", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Candidates) != 2 || preview.Source.Path != "" || preview.Candidates[0].Path != "skills/one" || preview.Candidates[1].Path != "skills/two" {
		t.Fatalf("unexpected candidates: %#v", preview)
	}
	pkg, err := ImportZIP(archive, "repo.zip", "")
	var selection *SelectionError
	if !errors.As(err, &selection) || len(selection.Candidates) != 2 || len(pkg.Files) != 0 {
		t.Fatalf("ambiguous import must return candidates and no partial package: %#v, %v", pkg, err)
	}
	pkg, err = ImportZIP(archive, "repo.zip", "skills/two/")
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Source.Path != "skills/two" || pkg.Candidate.Name != "Two" || len(pkg.Files) != 3 {
		t.Fatalf("wrong selected subtree: %#v", pkg)
	}
	for _, file := range pkg.Files {
		if strings.Contains(file.Path, "one") || strings.HasPrefix(file.Path, "skills/") || file.Path == "README.md" {
			t.Fatalf("unrelated or unnormalized file included: %q", file.Path)
		}
	}
	for _, selected := range []string{".", "missing", "skills", "skills/two/SKILL.md", "skills/../two", "/skills/two", `skills\two`} {
		if _, err := ImportZIP(archive, "repo.zip", selected); err == nil {
			t.Errorf("invalid/missing selection %q accepted", selected)
		}
	}
	chosen, err := InspectZIP(archive, "repo.zip", "skills/one")
	if err != nil || len(chosen.Candidates) != 1 || chosen.Source.Path != "skills/one" {
		t.Fatalf("explicit preview: %#v, %v", chosen, err)
	}
}

func TestZIPRootAndNestedSkills(t *testing.T) {
	archive := fixtureZIP(t,
		zipFixtureFile{"SKILL.md", fixtureManifest, 0},
		zipFixtureFile{"sub/SKILL.md", []byte("# Subskill"), 0},
		zipFixtureFile{"sub/notes.txt", []byte("notes"), 0},
	)
	if _, err := ImportZIP(archive, "root.zip", ""); err == nil {
		t.Fatal("root and nested skill require an explicit choice")
	}
	pkg, err := ImportZIP(archive, "root.zip", ".")
	if err != nil || len(pkg.Files) != 3 || pkg.Source.Path != "." {
		t.Fatalf("explicit root must preserve the complete subtree: %#v, %v", pkg, err)
	}
	pkg, err = ImportZIP(archive, "root.zip", "sub")
	if err != nil || len(pkg.Files) != 2 || pkg.Candidate.Name != "sub" {
		t.Fatalf("explicit nested skill: %#v, %v", pkg, err)
	}
	wrapped := fixtureZIP(t, zipFixtureFile{"outer/inner/SKILL.md", []byte("# Body"), 0})
	preview, err := InspectZIP(wrapped, "outer.zip", "")
	if err != nil || preview.Candidates[0].Path != "inner" {
		t.Fatalf("must strip exactly one wrapper, not every common ancestor: %#v, %v", preview, err)
	}
}

func TestZIPConventionalDotPrefix(t *testing.T) {
	archive := fixtureZIP(t,
		zipFixtureFile{"./", nil, fs.ModeDir | 0o755},
		zipFixtureFile{"./bundle/SKILL.md", fixtureManifest, 0},
		zipFixtureFile{"./bundle/references/guide.md", []byte("guide"), 0},
	)
	pkg, err := ImportZIP(archive, "bundle.zip", "")
	if err != nil || pkg.Source.Path != "." || len(pkg.Files) != 2 {
		t.Fatalf("conventional dot prefix failed: %#v, %v", pkg, err)
	}
}

func TestZIPRejectsUnsafePathsAndSpecialFilesGlobally(t *testing.T) {
	tests := []zipFixtureFile{
		{"../escape", nil, 0}, {"x/../escape", nil, 0}, {"./../escape", nil, 0},
		{"/absolute", nil, 0}, {`C:\absolute`, nil, 0}, {`x\escape`, nil, 0},
		{"x//y", nil, 0}, {"x/./y", nil, 0}, {"x/\x00y", nil, 0}, {"x/\ny", nil, 0},
		{"x/\xff", nil, 0}, {"x/ y", nil, 0}, {"x/y ", nil, 0}, {"x/y.", nil, 0},
		{"x/NUL.txt", nil, 0}, {"x/COM1", nil, 0}, {"x/file:stream", nil, 0},
		{strings.Repeat("a", maxPathBytes+1), nil, 0},
		{"unrelated/link", []byte("target"), fs.ModeSymlink | 0o777},
		{"unrelated/fifo", nil, fs.ModeNamedPipe | 0o600},
		{"unrelated/device", nil, fs.ModeDevice | 0o600},
		{"unrelated/socket", nil, fs.ModeSocket | 0o600},
		{"__MACOSX/../escape", nil, 0},
		{"__MACOSX/link", []byte("target"), fs.ModeSymlink | 0o777},
	}
	for i, bad := range tests {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			archive := fixtureZIP(t,
				zipFixtureFile{"README.md", []byte("root"), 0},
				zipFixtureFile{"good/SKILL.md", fixtureManifest, 0}, bad,
			)
			if _, err := InspectZIP(archive, "unsafe.zip", "good"); err == nil {
				t.Fatalf("unsafe entry accepted in unrelated subtree: %q mode=%v", bad.name, bad.mode)
			}
			if pkg, err := ImportZIP(archive, "unsafe.zip", "good"); err == nil || len(pkg.Files) != 0 {
				t.Fatalf("unsafe archive imported: %q", bad.name)
			}
		})
	}
}

func TestZIPRejectsCollisions(t *testing.T) {
	tests := [][]zipFixtureFile{
		{{"data.txt", nil, 0}, {"data.txt", nil, 0}},
		{{"data.txt", nil, 0}, {"DATA.txt", nil, 0}},
		{{"σ.txt", nil, 0}, {"ς.txt", nil, 0}},
		{{"Docs/a.txt", nil, 0}, {"docs/b.txt", nil, 0}},
		{{"Docs/", nil, fs.ModeDir | 0o755}, {"docs/file", nil, 0}},
		{{"data", nil, 0}, {"data/file", nil, 0}},
		{{"data", nil, 0}, {"data!sibling", nil, 0}, {"data/file", nil, 0}},
		{{"data/", nil, fs.ModeDir | 0o755}, {"data", nil, 0}},
		{{"empty/", nil, fs.ModeDir | 0o755}, {"empty/", nil, fs.ModeDir | 0o755}},
		{{"./data.txt", nil, 0}, {"data.txt", nil, 0}},
	}
	for i, files := range tests {
		t.Run(fmt.Sprintf("collision-%d", i), func(t *testing.T) {
			files = append(files, zipFixtureFile{"SKILL.md", fixtureManifest, 0})
			if _, err := InspectZIP(fixtureZIP(t, files...), "collision.zip", "."); err == nil {
				t.Fatalf("collision accepted: %#v", files)
			}
		})
	}
	// Explicit directory entries after implicit parents are ordinary ZIPs.
	valid := fixtureZIP(t,
		zipFixtureFile{"SKILL.md", fixtureManifest, 0},
		zipFixtureFile{"docs/a.txt", []byte("a"), 0},
		zipFixtureFile{"docs/", nil, fs.ModeDir | 0o755},
	)
	if _, err := ImportZIP(valid, "normal.zip", "."); err != nil {
		t.Fatalf("valid explicit directory rejected: %v", err)
	}
}

func TestZIPInvalidAndMissingManifests(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte("not a ZIP"), fixtureZIP(t), fixtureZIP(t, zipFixtureFile{"skill.md", fixtureManifest, 0}), fixtureZIP(t, zipFixtureFile{".DS_Store", nil, 0})} {
		if _, err := InspectZIP(raw, "bad.zip", ""); err == nil {
			t.Fatal("invalid or manifest-free ZIP accepted")
		}
	}
	if _, err := InspectZIP(fixtureZIP(t, zipFixtureFile{"SKILL.md", nil, 0}), "empty.zip", ""); err == nil {
		t.Fatal("empty SKILL.md accepted")
	}
	pkg, err := ImportZIP(fixtureZIP(t, zipFixtureFile{"SKILL.md", []byte("# Body"), 0}), "目录.zip", "")
	if err != nil || pkg.Candidate.Name != "目录" || pkg.Candidate.SuggestedID == "" {
		t.Fatalf("Unicode filename fallback: %#v, %v", pkg, err)
	}
}

// Header-only assets let size-limit tests avoid allocating large data. Preview
// must enforce these limits before attempting to open any of these entries.
func declaredSizeZIP(t *testing.T, sizes ...uint64) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	manifest, err := writer.Create("SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Write(fixtureManifest); err != nil {
		t.Fatal(err)
	}
	for i, size := range sizes {
		header := &zip.FileHeader{Name: fmt.Sprintf("assets/%03d.bin", i), Method: zip.Store, UncompressedSize64: size}
		header.SetMode(0o644)
		if _, err := writer.CreateRaw(header); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestZIPResourceLimits(t *testing.T) {
	t.Run("per-file", func(t *testing.T) {
		for _, size := range []uint64{uint64(domain.SkillFileMaxBytes + 1), ^uint64(0)} {
			if _, err := InspectZIP(declaredSizeZIP(t, size), "large.zip", ""); err == nil {
				t.Fatalf("oversized declared size %d accepted", size)
			}
		}
	})
	t.Run("file-count", func(t *testing.T) {
		sizes := make([]uint64, domain.SkillMaxFileCount)
		if _, err := InspectZIP(declaredSizeZIP(t, sizes...), "many.zip", ""); err == nil {
			t.Fatal("more than 500 files accepted")
		}
		if _, err := InspectZIP(declaredSizeZIP(t, sizes[:len(sizes)-1]...), "boundary.zip", ""); err != nil {
			t.Fatalf("exactly 500 files rejected: %v", err)
		}
	})
	t.Run("total", func(t *testing.T) {
		sizes := []uint64{10 << 20, 10 << 20, 10 << 20, 10 << 20, 10 << 20, 10 << 20, 4<<20 - uint64(len(fixtureManifest))}
		preview, err := InspectZIP(declaredSizeZIP(t, sizes...), "boundary.zip", "")
		if err != nil || preview.Candidates[0].TotalBytes != domain.SkillTotalMaxBytes {
			t.Fatalf("exactly 64 MiB rejected: %#v, %v", preview, err)
		}
		sizes[len(sizes)-1]++
		if _, err := InspectZIP(declaredSizeZIP(t, sizes...), "large.zip", ""); err == nil {
			t.Fatal("combined size over 64 MiB accepted")
		}
	})
	t.Run("compressed", func(t *testing.T) {
		if _, err := InspectZIP(make([]byte, maxArchiveBytes+1), "large.zip", ""); err == nil || !strings.Contains(err.Error(), "64 MiB") {
			t.Fatalf("oversized compressed input accepted or parsed before size check: %v", err)
		}
	})
	t.Run("archive-entry-count", func(t *testing.T) {
		files := make([]zipFixtureFile, 0, maxArchiveEntries+1)
		files = append(files, zipFixtureFile{"SKILL.md", fixtureManifest, 0})
		for i := 0; i < maxArchiveEntries; i++ {
			files = append(files, zipFixtureFile{fmt.Sprintf("empty-%05d/", i), nil, fs.ModeDir | 0o755})
		}
		if _, err := InspectZIP(fixtureZIP(t, files...), "many.zip", ""); err == nil {
			t.Fatal("too many archive entries accepted")
		}
	})
}

func TestZIPIntegrityVerification(t *testing.T) {
	const asset = "distinct fixture asset for CRC verification"
	archive := fixtureZIP(t,
		zipFixtureFile{"SKILL.md", fixtureManifest, 0},
		zipFixtureFile{"assets/binary.dat", []byte(asset), 0},
	)
	position := bytes.Index(archive, []byte(asset))
	if position < 0 {
		t.Fatal("fixture asset not found")
	}
	archive[position] ^= 0xff
	// Preview deliberately verifies only manifests; import verifies all bytes.
	if _, err := InspectZIP(archive, "crc.zip", ""); err != nil {
		t.Fatalf("preview unexpectedly decompressed unrelated content: %v", err)
	}
	if pkg, err := ImportZIP(archive, "crc.zip", ""); err == nil || len(pkg.Files) != 0 {
		t.Fatalf("bad CRC must fail without a partial package: %#v, %v", pkg, err)
	}
	manifestArchive := fixtureZIP(t, zipFixtureFile{"SKILL.md", fixtureManifest, 0})
	position = bytes.Index(manifestArchive, fixtureManifest)
	manifestArchive[position] ^= 1
	if _, err := InspectZIP(manifestArchive, "manifest-crc.zip", ""); err == nil {
		t.Fatal("bad manifest CRC accepted")
	}
}

func TestZIPRejectsMisleadingSizeAndCompressionBomb(t *testing.T) {
	for _, bomb := range []bool{false, true} {
		t.Run(fmt.Sprintf("bomb-%t", bomb), func(t *testing.T) {
			payload := []byte("larger than the advertised one byte")
			method := uint16(zip.Store)
			compressed := payload
			if bomb {
				payload = bytes.Repeat([]byte("z"), int(domain.SkillFileMaxBytes+1))
				var b bytes.Buffer
				w, err := flate.NewWriter(&b, flate.BestSpeed)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.Write(payload); err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				compressed, method = b.Bytes(), zip.Deflate
			}
			var b bytes.Buffer
			writer := zip.NewWriter(&b)
			manifest, err := writer.Create("SKILL.md")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := manifest.Write(fixtureManifest); err != nil {
				t.Fatal(err)
			}
			header := &zip.FileHeader{Name: "assets/bomb.bin", Method: method, UncompressedSize64: 1, CompressedSize64: uint64(len(compressed)), CRC32: crc32.ChecksumIEEE(payload)}
			header.SetMode(0o644)
			entry, err := writer.CreateRaw(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write(compressed); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if pkg, err := ImportZIP(b.Bytes(), "bomb.zip", ""); err == nil || len(pkg.Files) != 0 {
				t.Fatalf("misleading size accepted: %#v, %v", pkg, err)
			}
		})
	}
}

func TestZIPRejectsEncryptionAndUnsupportedMethods(t *testing.T) {
	for _, flagsAndMethod := range [][2]uint16{{1, zip.Store}, {0x40, zip.Store}, {0x2000, zip.Store}, {0, 99}} {
		var b bytes.Buffer
		writer := zip.NewWriter(&b)
		header := &zip.FileHeader{Name: "SKILL.md", Flags: flagsAndMethod[0], Method: flagsAndMethod[1]}
		header.SetMode(0o644)
		if _, err := writer.CreateRaw(header); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := InspectZIP(b.Bytes(), "unsupported.zip", ""); err == nil {
			t.Fatalf("unsupported flags/method accepted: %#v", flagsAndMethod)
		}
	}
}
