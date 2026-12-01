package skillpackage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	githubTimeout          = 30 * time.Second
	maxCommitResponseBytes = 1 << 20
)

var (
	githubOwnerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	githubRepoPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	commitPattern      = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
)

// GitHubClient only fetches public github.com repositories using the GitHub API
// and codeload hosts. It resolves a ref to a commit before downloading a ZIP.
// It sends no authentication or cookies and never follows redirects.
type GitHubClient struct {
	httpClient *http.Client
}

// NewGitHubClient constructs a bounded, unauthenticated GitHub client.
func NewGitHubClient() *GitHubClient {
	return NewGitHubClientWithHTTPClient(nil)
}

// NewGitHubClientWithHTTPClient permits an injected transport (e.g. offline
// fixtures). The client is not mutated. Its Jar and redirect policy are ignored;
// its timeout is capped at 30 seconds. A custom transport is trusted code and
// must not inject credentials or circumvent the requested destinations.
func NewGitHubClientWithHTTPClient(client *http.Client) *GitHubClient {
	bounded := &http.Client{
		Timeout: githubTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if client != nil {
		bounded.Transport = client.Transport
		if client.Timeout > 0 && client.Timeout < bounded.Timeout {
			bounded.Timeout = client.Timeout
		}
	}
	return &GitHubClient{httpClient: bounded}
}

// Inspect lists skills from an immutable snapshot of a public repository.
// Source.URL, Source.Commit and Candidate.Path form a pinned import request:
// Request{URL: preview.Source.URL, Ref: preview.Source.Commit, Path: choice.Path}.
func (c *GitHubClient) Inspect(ctx context.Context, req Request) (Preview, error) {
	ctx, cancel := context.WithTimeout(ctx, githubTimeout)
	defer cancel()
	archive, selected, source, err := c.load(ctx, req)
	if err != nil {
		return Preview{}, classifyContextError(err)
	}
	preview, err := archive.inspect(ctx, selected, source)
	return preview, classifyContextError(err)
}

// Import returns a complete selected subtree without writing or executing it.
// Callers wanting preview/import consistency should use the preview's commit,
// canonical URL and selected directory, not a mutable branch name.
func (c *GitHubClient) Import(ctx context.Context, req Request) (Package, error) {
	ctx, cancel := context.WithTimeout(ctx, githubTimeout)
	defer cancel()
	archive, selected, source, err := c.load(ctx, req)
	if err != nil {
		return Package{}, classifyContextError(err)
	}
	pkg, err := archive.importSelected(ctx, selected, source)
	return pkg, classifyContextError(err)
}

type githubLocation struct {
	owner    string
	repo     string
	ref      string
	selected string
}

func parseGitHubRequest(req Request) (githubLocation, error) {
	if len(req.URL) > 8192 || req.URL == "" || strings.TrimSpace(req.URL) != req.URL {
		return githubLocation{}, fmt.Errorf("请提供有效的公开 GitHub HTTPS 仓库 URL")
	}
	u, err := url.Parse(req.URL)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil ||
		u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(req.URL, "#") {
		return githubLocation{}, fmt.Errorf("仅支持 https://github.com 的公开仓库 URL，不允许凭据、端口、查询参数或片段")
	}
	escaped := strings.ToLower(u.EscapedPath())
	if strings.Contains(escaped, "%2f") || strings.Contains(escaped, "%5c") || strings.Contains(u.Path, "%") {
		return githubLocation{}, fmt.Errorf("GitHub URL 不允许编码的路径分隔符或多重编码")
	}
	name := strings.TrimPrefix(strings.TrimSuffix(u.Path, "/"), "/")
	if err := validatePath(name); err != nil {
		return githubLocation{}, fmt.Errorf("GitHub URL 路径无效：%w", err)
	}
	parts := strings.Split(name, "/")
	if len(parts) < 2 {
		return githubLocation{}, fmt.Errorf("GitHub URL 必须包含 owner/repository")
	}
	location := githubLocation{owner: parts[0], repo: strings.TrimSuffix(parts[1], ".git")}
	if !githubOwnerPattern.MatchString(location.owner) || !githubRepoPattern.MatchString(location.repo) || location.repo == "." || location.repo == ".." {
		return githubLocation{}, fmt.Errorf("GitHub owner 或 repository 名称无效")
	}
	if req.Ref != "" {
		if err := validateRef(req.Ref); err != nil {
			return githubLocation{}, err
		}
		location.ref = req.Ref
	}
	if len(parts) > 2 {
		if len(parts) < 4 || (parts[2] != "tree" && parts[2] != "blob") {
			return githubLocation{}, fmt.Errorf("仅支持 GitHub 仓库、tree 目录或 blob/SKILL.md URL")
		}
		tail := strings.Join(parts[3:], "/")
		if location.ref == "" {
			location.ref = parts[3]
		} else if tail != location.ref && !strings.HasPrefix(tail, location.ref+"/") {
			return githubLocation{}, fmt.Errorf("指定的 ref 与 GitHub URL 不匹配；覆盖 ref 时请使用仓库根 URL")
		}
		if err := validateRef(location.ref); err != nil {
			return githubLocation{}, err
		}
		remainder := strings.TrimPrefix(strings.TrimPrefix(tail, location.ref), "/")
		if parts[2] == "blob" {
			if remainder != "SKILL.md" && !strings.HasSuffix(remainder, "/SKILL.md") {
				return githubLocation{}, fmt.Errorf("GitHub blob URL 必须指向 SKILL.md；导入时会保留其整个目录")
			}
			location.selected = strings.TrimSuffix(remainder, "SKILL.md")
			location.selected = strings.TrimSuffix(location.selected, "/")
			if location.selected == "" {
				location.selected = "."
			}
		} else {
			location.selected = remainder
		}
	}
	if location.ref == "" {
		location.ref = "HEAD"
	}
	if req.Path != "" {
		location.selected = req.Path
	}
	location.selected, err = selectionPath(location.selected)
	if err != nil {
		return githubLocation{}, err
	}
	return location, nil
}

func validateRef(ref string) error {
	if len(ref) > 1024 || ref == "" || !utf8.ValidString(ref) || strings.ContainsAny(ref, "~^:?*[\\%") ||
		strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") {
		return fmt.Errorf("GitHub ref 必须是有效的分支、标签或提交 SHA")
	}
	for _, r := range ref {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("GitHub ref 不能包含空白或控制字符")
		}
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return fmt.Errorf("GitHub ref 路径段无效")
		}
	}
	return nil
}

func (c *GitHubClient) load(ctx context.Context, req Request) (*skillArchive, string, Source, error) {
	location, err := parseGitHubRequest(req)
	if err != nil {
		return nil, "", Source{}, err
	}
	apiURL := "https://api.github.com/repos/" + location.owner + "/" + location.repo + "/commits/" + url.PathEscape(location.ref)
	body, err := c.get(ctx, apiURL, maxCommitResponseBytes, false)
	if err != nil {
		return nil, "", Source{}, err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if !utf8.Valid(body) || json.Unmarshal(body, &commit) != nil || !commitPattern.MatchString(commit.SHA) {
		return nil, "", Source{}, &SourceError{Status: http.StatusBadGateway, Message: "GitHub 返回的提交信息无效"}
	}
	commit.SHA = strings.ToLower(commit.SHA)
	if commitPattern.MatchString(location.ref) && !strings.EqualFold(location.ref, commit.SHA) {
		return nil, "", Source{}, &SourceError{Status: http.StatusBadGateway, Message: "GitHub 返回的提交与指定 SHA 不一致"}
	}
	archiveURL := "https://codeload.github.com/" + location.owner + "/" + location.repo + "/zip/" + commit.SHA
	raw, err := c.get(ctx, archiveURL, maxArchiveBytes, true)
	if err != nil {
		return nil, "", Source{}, err
	}
	archive, err := openArchive(ctx, raw, location.repo)
	if err != nil {
		return nil, "", Source{}, err
	}
	source := Source{
		Kind: "github", URL: "https://github.com/" + location.owner + "/" + location.repo,
		Ref: location.ref, Commit: commit.SHA,
	}
	return archive, location.selected, source, nil
}

func (c *GitHubClient) get(ctx context.Context, target string, limit int64, archive bool) ([]byte, error) {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || (u.Host != "api.github.com" && u.Host != "codeload.github.com") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("GitHub 上游地址不在允许列表")
	}
	if err := ctx.Err(); err != nil {
		return nil, classifyContextError(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "LoopForge-Skill-Importer")
	request.Header.Set("Accept-Encoding", "identity")
	if !archive {
		request.Header.Set("Accept", "application/vnd.github+json")
		request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	client := c
	if client == nil || client.httpClient == nil {
		client = NewGitHubClient()
	}
	response, err := client.httpClient.Do(request)
	if err != nil {
		return nil, remoteTransportError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, upstreamStatusError(ctx, response)
	}
	if encoding := strings.TrimSpace(response.Header.Get("Content-Encoding")); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return nil, &SourceError{Status: http.StatusBadGateway, Message: "GitHub 返回了不支持的 HTTP 内容编码"}
	}
	tooLarge := func() error {
		if archive {
			return &SourceError{Status: http.StatusRequestEntityTooLarge, Message: "GitHub 仓库压缩包超过 64 MiB；请选择更小的仓库或上传技能 ZIP"}
		}
		return &SourceError{Status: http.StatusBadGateway, Message: "GitHub 返回的提交信息过大"}
	}
	if response.ContentLength > limit {
		return nil, tooLarge()
	}
	body, err := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, reader: response.Body}, limit+1))
	if err != nil {
		return nil, remoteTransportError(err)
	}
	if int64(len(body)) > limit {
		return nil, tooLarge()
	}
	return body, nil
}

func upstreamStatusError(ctx context.Context, response *http.Response) error {
	switch response.StatusCode {
	case http.StatusNotFound:
		return &SourceError{Status: http.StatusNotFound, Message: "找不到公开 GitHub 仓库或指定 ref（私有仓库不受支持）"}
	case http.StatusTooManyRequests:
		return &SourceError{Status: http.StatusTooManyRequests, Message: "GitHub 请求限流，请稍后重试"}
	case http.StatusUnauthorized:
		return &SourceError{Status: http.StatusForbidden, Message: "GitHub 拒绝匿名访问；仅支持公开仓库"}
	case http.StatusForbidden:
		// Secondary-rate-limit responses are not guaranteed to carry the
		// ordinary rate-limit headers. Inspect at most 4 KiB, never echo it.
		body, _ := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, reader: response.Body}, 4096))
		text := strings.ToLower(string(body))
		if response.Header.Get("X-RateLimit-Remaining") == "0" || response.Header.Get("Retry-After") != "" ||
			strings.Contains(text, "rate limit") || strings.Contains(text, "rate_limit") || strings.Contains(text, "abuse detection") {
			return &SourceError{Status: http.StatusTooManyRequests, Message: "GitHub 请求限流，请稍后重试"}
		}
		return &SourceError{Status: http.StatusForbidden, Message: "GitHub 拒绝匿名访问；仅支持公开仓库"}
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return &SourceError{Status: http.StatusGatewayTimeout, Message: "GitHub 请求超时，请稍后重试"}
	default:
		return &SourceError{Status: http.StatusBadGateway, Message: fmt.Sprintf("GitHub 上游返回 HTTP %d（不跟随重定向）", response.StatusCode)}
	}
}

func classifyContextError(err error) error {
	if err == nil {
		return nil
	}
	var source *SourceError
	if errors.As(err, &source) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return &SourceError{Status: 499, Message: "GitHub 导入已取消", Err: err}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &SourceError{Status: http.StatusGatewayTimeout, Message: "GitHub 请求超时，请稍后重试", Err: err}
	}
	return err
}

func remoteTransportError(err error) error {
	classified := classifyContextError(err)
	var source *SourceError
	if errors.As(classified, &source) {
		return classified
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return &SourceError{Status: http.StatusGatewayTimeout, Message: "GitHub 请求超时，请稍后重试", Err: err}
	}
	return &SourceError{Status: http.StatusBadGateway, Message: "无法读取 GitHub 公开仓库，请稍后重试", Err: err}
}
