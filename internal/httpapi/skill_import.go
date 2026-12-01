package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/skillpackage"

	"github.com/gin-gonic/gin"
)

// ZIP/GitHub acquisition is isolated from the catalog's authorization and
// atomic persistence. Tests can inject a downloader without outbound requests.
type skillPackageImporter interface {
	Inspect(context.Context, skillpackage.Request) (skillpackage.Preview, error)
	Import(context.Context, skillpackage.Request) (skillpackage.Package, error)
}

var skillImportIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type skillImportInput struct {
	skillpackage.Request
	ProjectID   string  `json:"projectId"`
	ID          string  `json:"id,omitempty"`
	Name        string  `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	filename    string
	zip         []byte
}

func (h *catalogHandlers) githubSkillImporter() skillPackageImporter {
	if h.skillImporter != nil {
		return h.skillImporter
	}
	return skillpackage.NewGitHubClient()
}

// Both routes accept JSON (public GitHub) and multipart (a local ZIP). They
// never consume scripts or instructions from the archive as executable code.
func readSkillImportInput(c *gin.Context) (skillImportInput, bool) {
	var input skillImportInput
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "请使用 application/json 或 multipart/form-data"})
		return input, false
	}
	switch mediaType {
	case "application/json":
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		decoder := json.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		err = decoder.Decode(&input)
		if err == nil {
			var extra any
			if decoder.Decode(&extra) != io.EOF {
				err = errors.New("请求必须是单个 JSON 对象")
			}
		}
		if err == nil && strings.TrimSpace(input.URL) == "" {
			err = errors.New("请提供公开 GitHub 仓库或技能目录链接 url")
		}
	case "multipart/form-data":
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, skillUploadBodyLimit)
		err = c.Request.ParseMultipartForm(8 << 20)
		if c.Request.MultipartForm != nil {
			defer c.Request.MultipartForm.RemoveAll()
		}
		if err != nil {
			break
		}
		form := c.Request.MultipartForm
		for key, values := range form.Value {
			if len(values) != 1 {
				err = fmt.Errorf("字段 %s 只能传入一次", key)
				break
			}
			switch key {
			case "projectId":
				input.ProjectID = values[0]
			case "id":
				input.ID = values[0]
			case "name":
				input.Name = values[0]
			case "description":
				value := values[0]
				input.Description = &value
			case "path":
				input.Path = values[0]
			default:
				err = fmt.Errorf("ZIP 导入不支持字段 %s", key)
			}
			if err != nil {
				break
			}
		}
		if err != nil {
			break
		}
		if len(form.File) != 1 || len(form.File["file"]) != 1 {
			err = errors.New("请通过 file 字段上传一个 ZIP 技能包")
			break
		}
		file := form.File["file"][0]
		input.filename = file.Filename
		if !strings.EqualFold(filepath.Ext(input.filename), ".zip") {
			err = errors.New("仅支持 .zip 技能包")
			break
		}
		if file.Size > domain.SkillTotalMaxBytes {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "ZIP 文件不能超过 64MB"})
			return input, false
		}
		reader, openErr := file.Open()
		if openErr != nil {
			err = errors.New("无法读取 ZIP 文件，请重新上传")
			break
		}
		input.zip, err = io.ReadAll(io.LimitReader(reader, domain.SkillTotalMaxBytes+1))
		reader.Close()
		if int64(len(input.zip)) > domain.SkillTotalMaxBytes {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "ZIP 文件不能超过 64MB"})
			return input, false
		}
	default:
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "请使用 application/json 或 multipart/form-data"})
		return input, false
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "导入请求超过大小限制"})
		} else {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无法读取导入请求：" + err.Error()})
		}
		return input, false
	}
	input.ProjectID = strings.TrimSpace(input.ProjectID)
	input.ID = strings.TrimSpace(input.ID)
	input.Name = strings.TrimSpace(input.Name)
	if input.Description != nil {
		value := strings.TrimSpace(*input.Description)
		input.Description = &value
	}
	return input, true
}

func (h *catalogHandlers) allowSkillImport(c *gin.Context, projectID string, preview bool) bool {
	if projectID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请先选择导入的目标项目"})
		return false
	}
	if _, exists := h.repo.Project(projectID); !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "项目不存在"})
		return false
	}
	if preview {
		return h.requireProjectReader(c, projectID)
	}
	return h.requireProjectWriter(c, projectID)
}

func (h *catalogHandlers) previewSkillImport(c *gin.Context) {
	input, ok := readSkillImportInput(c)
	if !ok || !h.allowSkillImport(c, input.ProjectID, true) {
		return
	}
	var preview skillpackage.Preview
	var err error
	if input.filename != "" {
		preview, err = skillpackage.InspectZIP(input.zip, input.filename, input.Path)
	} else {
		preview, err = h.githubSkillImporter().Inspect(c.Request.Context(), input.Request)
	}
	if err != nil {
		skillImportFail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"projectId": input.ProjectID, "source": preview.Source, "candidates": preview.Candidates})
}

func (h *catalogHandlers) importSkill(c *gin.Context) {
	input, ok := readSkillImportInput(c)
	if !ok || !h.allowSkillImport(c, input.ProjectID, false) {
		return
	}
	// Fail explicit ID conflicts before spending time downloading. The repo
	// repeats the check transactionally, so concurrent imports cannot replace.
	if input.ID != "" {
		if !skillImportIDPattern.MatchString(input.ID) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "技能标识只能包含字母、数字、点、下划线和连字符，以字母或数字开头（最长 64 位）"})
			return
		}
		if _, exists := h.repo.Skill(input.ID); exists {
			skillImportConflict(c, input.ID)
			return
		}
	}
	if !utf8.ValidString(input.Name) || utf8.RuneCountInString(input.Name) > 100 ||
		(input.Description != nil && (!utf8.ValidString(*input.Description) || utf8.RuneCountInString(*input.Description) > 4000)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "技能名称最多 100 字，描述最多 4000 字，且必须是有效 UTF-8 文本"})
		return
	}
	var pkg skillpackage.Package
	var err error
	if input.filename != "" {
		pkg, err = skillpackage.ImportZIP(input.zip, input.filename, input.Path)
	} else {
		pkg, err = h.githubSkillImporter().Import(c.Request.Context(), input.Request)
	}
	if err != nil {
		skillImportFail(c, err)
		return
	}
	id := firstNonEmpty(input.ID, pkg.Candidate.SuggestedID)
	if !skillImportIDPattern.MatchString(id) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无法从技能包推断有效标识，请显式提供 id（字母或数字开头，最长 64 位）"})
		return
	}
	name := firstNonEmpty(input.Name, pkg.Candidate.Name)
	if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 100 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供 1 至 100 字的技能名称 name"})
		return
	}
	description := pkg.Candidate.Description
	if input.Description != nil {
		description = *input.Description
	}
	skill := domain.SkillDefinition{
		ID: id, Name: name, ProjectID: input.ProjectID, Description: description,
		ImportedFrom: &domain.SkillImportSource{
			Kind: pkg.Source.Kind, URL: pkg.Source.URL, Ref: pkg.Source.Ref,
			Commit: pkg.Source.Commit, Path: pkg.Source.Path, Filename: pkg.Source.Filename,
			ImportedAt: time.Now().UTC(),
		},
	}
	files := make([]repo.SkillFileInput, len(pkg.Files))
	for i, f := range pkg.Files {
		files[i] = repo.SkillFileInput{Path: f.Path, Content: f.Content, Mode: f.Mode}
	}
	if err := h.repo.PutSkillSnapshot(skill, files, true); err != nil {
		if errors.Is(err, repo.ErrSkillExists) {
			skillImportConflict(c, id)
		} else {
			respond(c, err)
		}
		return
	}
	saved, _ := h.repo.Skill(id)
	c.JSON(http.StatusCreated, gin.H{"skill": saved, "source": pkg.Source})
}

func skillImportConflict(c *gin.Context, id string) {
	c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("技能标识「%s」已存在，请换一个标识；导入不会覆盖已有技能", id)})
}

func skillImportFail(c *gin.Context, err error) {
	var selection *skillpackage.SelectionError
	if errors.As(err, &selection) {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error(), "candidates": selection.Candidates})
		return
	}
	status := http.StatusBadRequest
	var upstream interface{ StatusCode() int }
	if errors.As(err, &upstream) {
		status = upstream.StatusCode()
	} else if errors.Is(err, context.DeadlineExceeded) {
		status = http.StatusGatewayTimeout
	} else if errors.Is(err, context.Canceled) {
		status = http.StatusRequestTimeout
	}
	c.JSON(status, gin.H{"error": err.Error()})
}
