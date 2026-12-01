package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/skillpackage"

	"github.com/gin-gonic/gin"
)

// stubSkillImporter replaces outbound GitHub traffic. It records the exact
// request the handler sent so tests can assert commit pinning and scope.
type stubSkillImporter struct {
	preview    skillpackage.Preview
	pkg        skillpackage.Package
	inspectErr error
	importErr  error
	inspected  []skillpackage.Request
	imported   []skillpackage.Request
}

func (s *stubSkillImporter) Inspect(_ context.Context, req skillpackage.Request) (skillpackage.Preview, error) {
	s.inspected = append(s.inspected, req)
	return s.preview, s.inspectErr
}

func (s *stubSkillImporter) Import(_ context.Context, req skillpackage.Request) (skillpackage.Package, error) {
	s.imported = append(s.imported, req)
	return s.pkg, s.importErr
}

// skillPackageZIP is a complete package: instructions, an executable script, a
// reference document and a binary asset inside one common wrapper directory.
// The script writes a marker so an import can prove it never ran.
func skillPackageZIP(t *testing.T, markerPath string) []byte {
	t.Helper()
	return zipBytes(t, map[string]string{
		"pdf-skill/SKILL.md":               "---\nname: PDF Helper\ndescription: 读取并总结 PDF\n---\n\n# PDF Helper\n参考 references/guide.md。\n",
		"pdf-skill/scripts/run.sh":         "#!/bin/sh\ntouch " + markerPath + "\n",
		"pdf-skill/references/guide.md":    "# 指南\n",
		"pdf-skill/assets/logo.bin":        string([]byte{0x89, 'P', 'N', 'G', 0x00, 0xff, 0x10}),
		"pdf-skill/scripts/nested/tool.md": "nested\n",
	}, map[string]fs.FileMode{"pdf-skill/scripts/run.sh": 0o755})
}

func skillImportUpload(t *testing.T, h http.Handler, path string, pkg []byte, filename string, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return requestMultipart(t, h, http.MethodPost, path, func(w *multipart.Writer) {
		addFilePart(w, "file", filename, pkg)
		for key, value := range fields {
			if err := w.WriteField(key, value); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func skillImportJSON(t *testing.T, h http.Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type skillImportPreviewBody struct {
	ProjectID  string                   `json:"projectId"`
	Source     skillpackage.Source      `json:"source"`
	Candidates []skillpackage.Candidate `json:"candidates"`
}

type skillImportResultBody struct {
	Skill  domain.SkillDefinition `json:"skill"`
	Source skillpackage.Source    `json:"source"`
}

func decodeImportPreview(t *testing.T, rec *httptest.ResponseRecorder) skillImportPreviewBody {
	t.Helper()
	var body skillImportPreviewBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("preview response %d %s: %v", rec.Code, rec.Body.String(), err)
	}
	return body
}

func decodeImportResult(t *testing.T, rec *httptest.ResponseRecorder) skillImportResultBody {
	t.Helper()
	var body skillImportResultBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("import response %d %s: %v", rec.Code, rec.Body.String(), err)
	}
	return body
}

func importErrorText(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error response %d %s: %v", rec.Code, rec.Body.String(), err)
	}
	return body.Error
}

// importedSkills counts snapshots created by an import. The test store also
// seeds shared platform skills, so a total count would not prove anything.
func importedSkills(s *repo.Store) []domain.SkillDefinition {
	var out []domain.SkillDefinition
	for _, skill := range s.Skills() {
		if skill.ImportedFrom != nil {
			out = append(out, skill)
		}
	}
	return out
}

func TestSkillPackageZIPPreviewAndImportKeepWholePackage(t *testing.T) {
	s := newSkillFileServer(t)
	h := skillFileHandler(t, s)
	marker := filepath.Join(t.TempDir(), "script-executed")
	pkg := skillPackageZIP(t, marker)

	preview := skillImportUpload(t, h, "/api/skills/import/preview", pkg, "pdf-skill.zip", map[string]string{"projectId": "platform"})
	if preview.Code != http.StatusOK {
		t.Fatalf("preview %d: %s", preview.Code, preview.Body.String())
	}
	got := decodeImportPreview(t, preview)
	if got.ProjectID != "platform" || got.Source.Kind != "zip" || got.Source.Filename != "pdf-skill.zip" {
		t.Fatalf("unexpected preview source: %+v", got)
	}
	if len(got.Candidates) != 1 {
		t.Fatalf("want one candidate: %+v", got.Candidates)
	}
	candidate := got.Candidates[0]
	if candidate.Path != "." || candidate.Name != "PDF Helper" || candidate.Description != "读取并总结 PDF" {
		t.Fatalf("unexpected candidate: %+v", candidate)
	}
	if candidate.SuggestedID != "pdf-helper" || got.Source.Path != "." {
		t.Fatalf("unexpected suggestion: %+v %+v", candidate, got.Source)
	}
	if candidate.FileCount != 5 {
		t.Fatalf("preview must list every package file: %+v", candidate.Files)
	}
	modes := map[string]uint32{}
	for _, file := range candidate.Files {
		modes[file.Path] = file.Mode
	}
	if modes["scripts/run.sh"] != 0o755 || modes["SKILL.md"] != 0o644 {
		t.Fatalf("preview must report executable bits: %+v", modes)
	}
	if len(importedSkills(s)) != 0 || len(s.SkillFileRefs("pdf-helper")) != 0 {
		t.Fatal("preview must not write anything")
	}

	// The metadata is inferred, so only the target project travels with the import.
	imported := skillImportUpload(t, h, "/api/skills/import", pkg, "pdf-skill.zip", map[string]string{"projectId": "platform"})
	if imported.Code != http.StatusCreated {
		t.Fatalf("import %d: %s", imported.Code, imported.Body.String())
	}
	result := decodeImportResult(t, imported)
	if result.Skill.ID != "pdf-helper" || result.Skill.Name != "PDF Helper" || result.Skill.ProjectID != "platform" {
		t.Fatalf("unexpected skill: %+v", result.Skill)
	}
	if result.Skill.ImportedFrom == nil || result.Skill.ImportedFrom.Kind != "zip" ||
		result.Skill.ImportedFrom.Filename != "pdf-skill.zip" || result.Skill.ImportedFrom.Path != "." ||
		time.Since(result.Skill.ImportedFrom.ImportedAt) > time.Hour {
		t.Fatalf("import must record provenance: %+v", result.Skill.ImportedFrom)
	}
	// Importing a snapshot is not a SkillHub subscription: files stay editable.
	if result.Skill.Source != nil {
		t.Fatalf("import must not create a managed subscription: %+v", result.Skill.Source)
	}
	if result.Source.Kind != "zip" || result.Source.Filename != "pdf-skill.zip" {
		t.Fatalf("unexpected import source: %+v", result.Source)
	}

	refs := s.SkillFileRefs("pdf-helper")
	if len(refs) != 5 {
		t.Fatalf("every package file must be stored: %+v", refs)
	}
	byPath := map[string]domain.SkillFileRef{}
	for _, ref := range refs {
		byPath[ref.Path] = ref
	}
	if byPath["scripts/run.sh"].Mode != 0o755 {
		t.Fatalf("executable bit lost: %+v", byPath["scripts/run.sh"])
	}
	if content, ok := s.SkillFileContent("pdf-helper", "scripts/run.sh"); !ok || string(content) != "#!/bin/sh\ntouch "+marker+"\n" {
		t.Fatalf("script bytes must be preserved verbatim: %q", content)
	}
	if content, ok := s.SkillFileContent("pdf-helper", "assets/logo.bin"); !ok || !bytes.Equal(content, []byte{0x89, 'P', 'N', 'G', 0x00, 0xff, 0x10}) {
		t.Fatalf("binary asset must be preserved byte for byte: %v", content)
	}
	if content, ok := s.SkillFileContent("pdf-helper", "SKILL.md"); !ok || !strings.HasPrefix(string(content), "---\nname: PDF Helper") {
		t.Fatalf("SKILL.md must keep its frontmatter: %q", content)
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("import must never run package scripts: %v", err)
	}
}

func TestSkillPackageImportRequiresExplicitDirectory(t *testing.T) {
	s := newSkillFileServer(t)
	h := skillFileHandler(t, s)
	pkg := zipBytes(t, map[string]string{
		"first/SKILL.md":      "---\nname: First Skill\n---\nfirst\n",
		"first/scripts/a.sh":  "#!/bin/sh\n",
		"second/SKILL.md":     "---\nname: Second Skill\n---\nsecond\n",
		"second/notes/doc.md": "doc\n",
	}, map[string]fs.FileMode{"first/scripts/a.sh": 0o755})

	preview := skillImportUpload(t, h, "/api/skills/import/preview", pkg, "two.zip", map[string]string{"projectId": "platform"})
	if preview.Code != http.StatusOK {
		t.Fatalf("preview %d: %s", preview.Code, preview.Body.String())
	}
	got := decodeImportPreview(t, preview)
	if len(got.Candidates) != 2 || got.Candidates[0].Path != "first" || got.Candidates[1].Path != "second" {
		t.Fatalf("want both directories in order: %+v", got.Candidates)
	}
	if got.Source.Path != "" {
		t.Fatalf("an unselected preview has no source path: %+v", got.Source)
	}

	ambiguous := skillImportUpload(t, h, "/api/skills/import", pkg, "two.zip", map[string]string{"projectId": "platform"})
	if ambiguous.Code != http.StatusUnprocessableEntity {
		t.Fatalf("ambiguous import must ask for a path: %d %s", ambiguous.Code, ambiguous.Body.String())
	}
	var asked struct {
		Error      string                   `json:"error"`
		Candidates []skillpackage.Candidate `json:"candidates"`
	}
	if err := json.Unmarshal(ambiguous.Body.Bytes(), &asked); err != nil || len(asked.Candidates) != 2 || !strings.Contains(asked.Error, "path") {
		t.Fatalf("ambiguous import response: %s %v", ambiguous.Body.String(), err)
	}
	if len(importedSkills(s)) != 0 {
		t.Fatal("a rejected import must not create a skill")
	}

	chosen := skillImportUpload(t, h, "/api/skills/import", pkg, "two.zip", map[string]string{"projectId": "platform", "path": "second"})
	if chosen.Code != http.StatusCreated {
		t.Fatalf("path selection %d: %s", chosen.Code, chosen.Body.String())
	}
	result := decodeImportResult(t, chosen)
	if result.Skill.ID != "second-skill" || result.Source.Path != "second" {
		t.Fatalf("unexpected selection: %+v %+v", result.Skill, result.Source)
	}
	paths := []string{}
	for _, ref := range s.SkillFileRefs(result.Skill.ID) {
		paths = append(paths, ref.Path)
	}
	if strings.Join(paths, ",") != "SKILL.md,notes/doc.md" {
		t.Fatalf("only the chosen directory may be imported: %v", paths)
	}
}

func TestSkillPackageImportNeverOverwrites(t *testing.T) {
	s := newSkillFileServer(t)
	h := skillFileHandler(t, s)
	if err := s.CreateSkill(domain.SkillDefinition{ID: "kept", Name: "Kept", ProjectID: "platform", Content: "# original"}); err != nil {
		t.Fatal(err)
	}
	pkg := skillPackageZIP(t, filepath.Join(t.TempDir(), "never"))

	first := skillImportUpload(t, h, "/api/skills/import", pkg, "pdf-skill.zip", map[string]string{"projectId": "platform", "id": "kept"})
	if first.Code != http.StatusConflict {
		t.Fatalf("existing id must conflict: %d %s", first.Code, first.Body.String())
	}
	if text := importErrorText(t, first); !strings.Contains(text, "不会覆盖") {
		t.Fatalf("conflict must explain that nothing is replaced: %q", text)
	}
	saved, ok := s.Skill("kept")
	if !ok || saved.Name != "Kept" || saved.ImportedFrom != nil || len(s.SkillFileRefs("kept")) != 1 {
		t.Fatalf("the existing skill must stay untouched: %+v", saved)
	}
	if content, ok := s.SkillFileContent("kept", "SKILL.md"); !ok || string(content) != "# original" {
		t.Fatalf("original SKILL.md must survive: %q", content)
	}

	if created := skillImportUpload(t, h, "/api/skills/import", pkg, "pdf-skill.zip", map[string]string{"projectId": "platform", "id": "fresh"}); created.Code != http.StatusCreated {
		t.Fatalf("a new id must import: %d %s", created.Code, created.Body.String())
	}
	again := skillImportUpload(t, h, "/api/skills/import", pkg, "pdf-skill.zip", map[string]string{"projectId": "platform", "id": "fresh"})
	if again.Code != http.StatusConflict {
		t.Fatalf("re-importing the same id must conflict: %d %s", again.Code, again.Body.String())
	}
	if content, ok := s.SkillFileContent("fresh", "scripts/run.sh"); !ok || !strings.HasPrefix(string(content), "#!/bin/sh") {
		t.Fatalf("the first import must remain intact: %q", content)
	}
}

func TestSkillPackageImportRejectsInvalidInput(t *testing.T) {
	valid := zipBytes(t, map[string]string{"SKILL.md": "---\nname: Solo\n---\nbody\n"}, nil)
	noManifest := zipBytes(t, map[string]string{"readme.md": "no skill here\n"}, nil)
	longName := strings.Repeat("技", 101)

	for _, tc := range []struct {
		name   string
		status int
		send   func(t *testing.T, h http.Handler) *httptest.ResponseRecorder
	}{
		{name: "missing project", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportUpload(t, h, "/api/skills/import", valid, "solo.zip", nil)
		}},
		{name: "unknown project", status: http.StatusNotFound, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportUpload(t, h, "/api/skills/import", valid, "solo.zip", map[string]string{"projectId": "absent"})
		}},
		{name: "not a zip", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportUpload(t, h, "/api/skills/import", valid, "solo.tar.gz", map[string]string{"projectId": "platform"})
		}},
		{name: "missing file", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return requestMultipart(t, h, http.MethodPost, "/api/skills/import", func(w *multipart.Writer) {
				if err := w.WriteField("projectId", "platform"); err != nil {
					t.Fatal(err)
				}
			})
		}},
		{name: "unknown field", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportUpload(t, h, "/api/skills/import", valid, "solo.zip", map[string]string{"projectId": "platform", "shared": "true"})
		}},
		{name: "duplicate field", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return requestMultipart(t, h, http.MethodPost, "/api/skills/import", func(w *multipart.Writer) {
				addFilePart(w, "file", "solo.zip", valid)
				for range 2 {
					if err := w.WriteField("projectId", "platform"); err != nil {
						t.Fatal(err)
					}
				}
			})
		}},
		{name: "no SKILL.md", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportUpload(t, h, "/api/skills/import", noManifest, "empty.zip", map[string]string{"projectId": "platform"})
		}},
		{name: "invalid id", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportUpload(t, h, "/api/skills/import", valid, "solo.zip", map[string]string{"projectId": "platform", "id": "../escape"})
		}},
		{name: "name too long", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportUpload(t, h, "/api/skills/import", valid, "solo.zip", map[string]string{"projectId": "platform", "name": longName})
		}},
		{name: "unsupported media type", status: http.StatusUnsupportedMediaType, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "/api/skills/import", strings.NewReader("projectId=platform"))
			req.Header.Set("Content-Type", "text/plain")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			return rec
		}},
		{name: "json without url", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportJSON(t, h, "/api/skills/import", `{"projectId":"platform"}`)
		}},
		{name: "json unknown field", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportJSON(t, h, "/api/skills/import", `{"projectId":"platform","url":"https://github.com/acme/skills","shared":true}`)
		}},
		{name: "json trailing data", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportJSON(t, h, "/api/skills/import", `{"projectId":"platform","url":"https://github.com/acme/skills"} {}`)
		}},
		{name: "not github", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportJSON(t, h, "/api/skills/import", `{"projectId":"platform","url":"https://example.com/acme/skills"}`)
		}},
		{name: "credentials in url", status: http.StatusBadRequest, send: func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return skillImportJSON(t, h, "/api/skills/import/preview", `{"projectId":"platform","url":"https://user:secret@github.com/acme/skills"}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSkillFileServer(t)
			h := skillFileHandler(t, s)
			rec := tc.send(t, h)
			if rec.Code != tc.status {
				t.Fatalf("%s: want %d, got %d: %s", tc.name, tc.status, rec.Code, rec.Body.String())
			}
			if created := importedSkills(s); len(created) != 0 {
				t.Fatalf("%s must not create a skill: %+v", tc.name, created)
			}
		})
	}
}

func TestSkillPackageImportUsesProjectAccess(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s := newSkillFileServer(t)
	h := skillFileHandler(t, s)
	session := func(login string) *http.Cookie {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/api/auth/register", bytes.NewBufferString(`{"login":"`+login+`","password":"secret1"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://localhost")
		req.RemoteAddr = "192.0.2.11:1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || len(rec.Result().Cookies()) != 1 {
			t.Fatalf("register %s: %d %s", login, rec.Code, rec.Body.String())
		}
		return rec.Result().Cookies()[0]
	}
	session("admin")
	session("owner")
	member, viewer, other := session("member"), session("viewer"), session("other")
	ownerUser, _ := s.UserByLoginName("owner")
	memberUser, _ := s.UserByLoginName("member")
	viewerUser, _ := s.UserByLoginName("viewer")
	if err := s.PutProject(domain.Project{ID: "p1", Name: "P1", OwnerID: ownerUser.ID, Members: []domain.ProjectMember{
		{UserID: memberUser.ID, Role: "member"}, {UserID: viewerUser.ID, Role: "viewer"},
	}}); err != nil {
		t.Fatal(err)
	}
	pkg := skillPackageZIP(t, filepath.Join(t.TempDir(), "never"))
	upload := func(cookie *http.Cookie, path, id string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		addFilePart(w, "file", "pdf-skill.zip", pkg)
		for key, value := range map[string]string{"projectId": "p1", "id": id} {
			if err := w.WriteField(key, value); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, &buf)
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.Header.Set("Origin", "http://localhost")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	for _, cookie := range []*http.Cookie{other, session("outsider")} {
		if rec := upload(cookie, "/api/skills/import/preview", ""); rec.Code != http.StatusForbidden {
			t.Fatalf("outsiders must not preview into a project: %d %s", rec.Code, rec.Body.String())
		}
		if rec := upload(cookie, "/api/skills/import", "denied"); rec.Code != http.StatusForbidden {
			t.Fatalf("outsiders must not import into a project: %d %s", rec.Code, rec.Body.String())
		}
	}
	if _, ok := s.Skill("denied"); ok {
		t.Fatal("a denied import must not write")
	}
	if rec := upload(viewer, "/api/skills/import/preview", ""); rec.Code != http.StatusOK {
		t.Fatalf("viewers may read a preview: %d %s", rec.Code, rec.Body.String())
	}
	if rec := upload(viewer, "/api/skills/import", "viewer-skill"); rec.Code != http.StatusForbidden {
		t.Fatalf("viewers must not import: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := s.Skill("viewer-skill"); ok {
		t.Fatal("a viewer import must not write")
	}
	if rec := upload(member, "/api/skills/import", "member-skill"); rec.Code != http.StatusCreated {
		t.Fatalf("members may import: %d %s", rec.Code, rec.Body.String())
	}
	if saved, ok := s.Skill("member-skill"); !ok || saved.ProjectID != "p1" {
		t.Fatalf("member import must stay in its project: %+v", saved)
	}
}

func TestSkillPackageImportPinsGitHubPreview(t *testing.T) {
	s := newSkillFileServer(t)
	commit := strings.Repeat("ab", 20)
	stub := &stubSkillImporter{
		preview: skillpackage.Preview{
			Source: skillpackage.Source{Kind: "github", URL: "https://github.com/acme/skills", Ref: "main", Commit: commit},
			Candidates: []skillpackage.Candidate{{
				Path: "skills/pdf", Name: "PDF 助手", Description: "读取 PDF", SuggestedID: "pdf-helper", FileCount: 2, TotalBytes: 12,
				Files: []skillpackage.FileInfo{{Path: "SKILL.md", Size: 7, Mode: 0o644}, {Path: "scripts/x.sh", Size: 5, Mode: 0o755}},
			}},
		},
		pkg: skillpackage.Package{
			Candidate: skillpackage.Candidate{Path: "skills/pdf", Name: "PDF 助手", Description: "读取 PDF", SuggestedID: "pdf-helper", FileCount: 2},
			Source:    skillpackage.Source{Kind: "github", URL: "https://github.com/acme/skills", Ref: commit, Commit: commit, Path: "skills/pdf"},
			Files: []skillpackage.File{
				{Path: "SKILL.md", Content: []byte("# pdf\n"), Mode: 0o644},
				{Path: "scripts/x.sh", Content: []byte("#!/bin/sh\n"), Mode: 0o755},
			},
		},
	}
	h := &catalogHandlers{deps: &deps{repo: s}, skillImporter: stub}

	previewReq := httptest.NewRequest(http.MethodPost, "/api/skills/import/preview",
		bytes.NewBufferString(`{"projectId":"platform","url":"https://github.com/acme/skills/tree/main/skills/pdf"}`))
	previewReq.Header.Set("Content-Type", "application/json")
	previewRec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(previewRec)
	c.Request = previewReq
	h.previewSkillImport(c)
	if previewRec.Code != http.StatusOK {
		t.Fatalf("preview %d: %s", previewRec.Code, previewRec.Body.String())
	}
	preview := decodeImportPreview(t, previewRec)
	if preview.Source.Commit != commit || preview.Candidates[0].Path != "skills/pdf" {
		t.Fatalf("preview must pin a commit: %+v", preview)
	}
	if len(stub.inspected) != 1 || stub.inspected[0].URL != "https://github.com/acme/skills/tree/main/skills/pdf" {
		t.Fatalf("preview must forward the GitHub URL: %+v", stub.inspected)
	}

	// The client confirms exactly the previewed commit and directory.
	body := fmt.Sprintf(`{"projectId":"platform","url":"https://github.com/acme/skills","ref":%q,"path":"skills/pdf","id":"pdf-helper","name":"PDF 助手"}`, commit)
	importReq := httptest.NewRequest(http.MethodPost, "/api/skills/import", bytes.NewBufferString(body))
	importReq.Header.Set("Content-Type", "application/json")
	importRec := httptest.NewRecorder()
	c, _ = gin.CreateTestContext(importRec)
	c.Request = importReq
	h.importSkill(c)
	if importRec.Code != http.StatusCreated {
		t.Fatalf("import %d: %s", importRec.Code, importRec.Body.String())
	}
	if len(stub.imported) != 1 {
		t.Fatalf("want one import call: %+v", stub.imported)
	}
	sent := stub.imported[0]
	if sent.URL != "https://github.com/acme/skills" || sent.Ref != commit || sent.Path != "skills/pdf" {
		t.Fatalf("import must pin the previewed source: %+v", sent)
	}
	saved, ok := s.Skill("pdf-helper")
	if !ok || saved.ImportedFrom == nil || saved.ImportedFrom.Commit != commit || saved.ImportedFrom.URL != "https://github.com/acme/skills" {
		t.Fatalf("provenance must record the pinned commit: %+v", saved.ImportedFrom)
	}
	if refs := s.SkillFileRefs("pdf-helper"); len(refs) != 2 || refs[1].Mode != 0o755 {
		t.Fatalf("import must keep the whole package: %+v", refs)
	}
}

func TestSkillPackageImportMapsSourceErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"rate limited", &skillpackage.SourceError{Status: http.StatusTooManyRequests, Message: "GitHub 请求限流，请稍后重试"}, http.StatusTooManyRequests},
		{"not found", &skillpackage.SourceError{Status: http.StatusNotFound, Message: "找不到公开 GitHub 仓库"}, http.StatusNotFound},
		{"timeout", context.DeadlineExceeded, http.StatusGatewayTimeout},
		{"cancelled", context.Canceled, http.StatusRequestTimeout},
		{"selection", &skillpackage.SelectionError{Candidates: []skillpackage.Candidate{{Path: "a"}, {Path: "b"}}}, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSkillFileServer(t)
			h := &catalogHandlers{deps: &deps{repo: s}, skillImporter: &stubSkillImporter{importErr: tc.err}}
			req := httptest.NewRequest(http.MethodPost, "/api/skills/import", bytes.NewBufferString(`{"projectId":"platform","url":"https://github.com/acme/skills"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = req
			h.importSkill(c)
			if rec.Code != tc.status {
				t.Fatalf("want %d, got %d: %s", tc.status, rec.Code, rec.Body.String())
			}
			if text := importErrorText(t, rec); strings.TrimSpace(text) == "" {
				t.Fatalf("errors must be explained: %s", rec.Body.String())
			}
			if created := importedSkills(s); len(created) != 0 {
				t.Fatalf("a failed import must not write: %+v", created)
			}
		})
	}
}

func TestSkillSaveCannotForgeImportProvenance(t *testing.T) {
	s := newSkillFileServer(t)
	h := skillFileHandler(t, s)
	req := httptest.NewRequest(http.MethodPut, "/api/skills", bytes.NewBufferString(`{"id":"spoof","name":"Spoof","projectId":"platform","content":"# x","importedFrom":{"kind":"github","url":"https://github.com/acme/skills","commit":"`+strings.Repeat("ab", 20)+`","path":"."}}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save %d: %s", rec.Code, rec.Body.String())
	}
	saved, ok := s.Skill("spoof")
	if !ok || saved.ImportedFrom != nil {
		t.Fatalf("provenance is server-owned: %+v", saved.ImportedFrom)
	}
}

func TestAssistantSkillImportToolScopesProject(t *testing.T) {
	store := newSkillFileServer(t)
	user, ok := store.UserByLoginName("demo-owner")
	if !ok {
		t.Fatal("seed user")
	}
	if err := store.PutProject(domain.Project{ID: "other", Name: "Other"}); err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("cd", 20)
	stub := &stubSkillImporter{pkg: skillpackage.Package{
		Candidate: skillpackage.Candidate{Path: ".", Name: "AI 技能", SuggestedID: "ai-skill", FileCount: 1},
		Source:    skillpackage.Source{Kind: "github", URL: "https://github.com/acme/ai", Ref: commit, Commit: commit, Path: "."},
		Files:     []skillpackage.File{{Path: "SKILL.md", Content: []byte("# ai\n"), Mode: 0o644}},
	}}
	d := &deps{repo: store}
	catalog := &catalogHandlers{deps: d, skillImporter: stub}
	router := gin.New()
	router.POST("/api/skills/import", catalog.importSkill)
	router.POST("/api/skills/import/preview", catalog.previewSkillImport)
	h := &assistantHandlers{deps: d, api: router}
	call := func(ctx context.Context, projectID string, args map[string]any) (string, error) {
		return h.callAssistantPlatform(ctx, user, projectID, assistantMCPCall{Server: "agentflow", Tool: "skills_import", Arguments: args})
	}
	auto := withAssistantExecMode(context.Background(), assistantExecMode{AutoWrite: true})

	if _, err := call(auto, "", map[string]any{"body": map[string]any{"url": "https://github.com/acme/ai"}}); err == nil || !strings.Contains(err.Error(), "请先选择当前项目") {
		t.Fatalf("import without a current project must be refused: %v", err)
	}
	if _, err := call(auto, "platform", map[string]any{"body": "raw"}); err == nil || !strings.Contains(err.Error(), "JSON body") {
		t.Fatalf("import requires a JSON body: %v", err)
	}
	if _, err := call(auto, "platform", map[string]any{"body": map[string]any{"url": "https://github.com/acme/ai", "projectId": 42}}); err == nil || !strings.Contains(err.Error(), "projectId 必须是字符串") {
		t.Fatalf("a non-string project must be refused: %v", err)
	}
	if _, err := call(auto, "platform", map[string]any{"body": map[string]any{"url": "https://github.com/acme/ai", "projectId": "other"}}); err == nil || !strings.Contains(err.Error(), "不属于当前项目") {
		t.Fatalf("a foreign project must be refused: %v", err)
	}
	if _, err := call(context.Background(), "platform", map[string]any{"body": map[string]any{"url": "https://github.com/acme/ai"}}); err == nil || !strings.Contains(err.Error(), "drafts") {
		t.Fatalf("confirm mode must route the import to drafts: %v", err)
	}
	if len(stub.imported) != 0 {
		t.Fatalf("refused calls must not reach the downloader: %+v", stub.imported)
	}

	var observed []domain.AssistantAssetRef
	ctx := context.WithValue(auto, assistantAssetObserverKey{}, func(asset domain.AssistantAssetRef) {
		observed = append(observed, asset)
	})
	text, err := h.callAssistantPlatform(ctx, user, "platform", assistantMCPCall{
		Server: "agentflow", Tool: "skills_import",
		Arguments: map[string]any{"body": map[string]any{"url": "https://github.com/acme/ai", "ref": commit}},
	})
	if err != nil {
		t.Fatalf("scoped import: %v", err)
	}
	if !strings.Contains(text, "ai-skill") {
		t.Fatalf("import result should name the new skill: %s", text)
	}
	if len(stub.imported) != 1 || stub.imported[0].Ref != commit {
		t.Fatalf("the tool must pin the requested commit: %+v", stub.imported)
	}
	saved, ok := store.Skill("ai-skill")
	if !ok || saved.ProjectID != "platform" {
		t.Fatalf("the import must land in the current project: %+v", saved)
	}
	if len(observed) != 1 || observed[0].Kind != "skill" || observed[0].ID != "ai-skill" || observed[0].ProjectID != "platform" {
		t.Fatalf("the reply should reference the imported skill: %+v", observed)
	}

	tools, err := h.callAssistantPlatform(context.Background(), user, "platform", assistantMCPCall{Server: "agentflow", Tool: "tools/list"})
	if err != nil || !strings.Contains(tools, "skills_import") || !strings.Contains(tools, "skills_import_preview") {
		t.Fatalf("tools/list must expose the import tools: %s %v", tools, err)
	}
}

func TestSkillSnapshotCreationIsAtomic(t *testing.T) {
	s := newSkillFileServer(t)
	skill := domain.SkillDefinition{ID: "atomic", Name: "Atomic", ProjectID: "platform"}
	files := []repo.SkillFileInput{{Path: "SKILL.md", Content: []byte("# a"), Mode: 0o644}}
	if err := s.PutSkillSnapshot(skill, files, true); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if err := s.PutSkillSnapshot(skill, files, true); !errors.Is(err, repo.ErrSkillExists) {
		t.Fatalf("a second create must not overwrite: %v", err)
	}

	broken := domain.SkillDefinition{ID: "broken", Name: "Broken", ProjectID: "platform"}
	if err := s.PutSkillSnapshot(broken, []repo.SkillFileInput{
		{Path: "SKILL.md", Content: []byte("# ok")},
		{Path: "../escape.md", Content: []byte("bad")},
	}, true); err == nil {
		t.Fatal("an invalid member path must fail the whole snapshot")
	}
	if _, ok := s.Skill("broken"); ok {
		t.Fatal("a failed snapshot must leave no skill row")
	}
	if refs := s.SkillFileRefs("broken"); len(refs) != 0 {
		t.Fatalf("a failed snapshot must leave no files: %+v", refs)
	}
	if refs := s.SkillFileRefs("atomic"); len(refs) != 1 || refs[0].Path != "SKILL.md" {
		t.Fatalf("the successful snapshot must stay intact: %+v", refs)
	}
}

func TestAssistantSkillImportDraftScoping(t *testing.T) {
	// The chat's project is injected before schema validation, because import
	// requires projectId but never derives a name from the asset id.
	draft := &assistantDraft{Tool: "skills_import", Body: json.RawMessage(`{"url":"https://github.com/acme/skills"}`)}
	if err := validateAssistantDraft(draft, "platform"); err != nil {
		t.Fatalf("import draft: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(draft.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["projectId"] != "platform" {
		t.Fatalf("the chat project must scope the draft: %v", body)
	}
	if _, exists := body["name"]; exists {
		t.Fatalf("the package metadata supplies the name: %v", body)
	}

	for _, raw := range []string{
		`{"url":"https://github.com/acme/skills","projectId":"other"}`,
		`{"url":"https://github.com/acme/skills","shared":true}`,
	} {
		if err := validateAssistantDraft(&assistantDraft{Tool: "skills_import", Body: json.RawMessage(raw)}, "platform"); err == nil {
			t.Fatalf("draft %s must be refused", raw)
		}
	}
	if err := validateAssistantDraft(&assistantDraft{Tool: "skills_import", Body: json.RawMessage(`{"url":"https://github.com/acme/skills"}`)}, ""); err == nil {
		t.Fatal("a chat without a project must not draft an import")
	}
	if err := validateAssistantDraft(&assistantDraft{Tool: "skills_import", Body: json.RawMessage(`{"projectId":"platform"}`)}, "platform"); err == nil {
		t.Fatal("a draft without a repository URL must be refused")
	}
}
