package skillpackage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fixtureSHA = "0123456789abcdef0123456789abcdef01234567"

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func fixtureResponse(request *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)), Request: request,
	}
}

func fixtureGitHubClient(t *testing.T, archive []byte, requests *[]string) *GitHubClient {
	t.Helper()
	return NewGitHubClientWithHTTPClient(&http.Client{Transport: fixtureTransport(func(request *http.Request) (*http.Response, error) {
		if requests != nil {
			*requests = append(*requests, request.URL.String())
		}
		if request.Method != http.MethodGet || request.URL.Scheme != "https" || request.Header.Get("Authorization") != "" || request.Header.Get("Cookie") != "" || request.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("unsafe request: method=%q url=%q headers=%v", request.Method, request.URL, request.Header)
		}
		if deadline, ok := request.Context().Deadline(); !ok || time.Until(deadline) > githubTimeout {
			t.Errorf("missing/bad request deadline: %v, %t", deadline, ok)
		}
		switch request.URL.Host {
		case "api.github.com":
			if request.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
				t.Error("missing GitHub API version header")
			}
			return fixtureResponse(request, 200, []byte(`{"sha":"`+fixtureSHA+`"}`)), nil
		case "codeload.github.com":
			if !strings.HasSuffix(request.URL.Path, "/zip/"+fixtureSHA) {
				t.Errorf("download is not pinned to resolved commit: %s", request.URL)
			}
			return fixtureResponse(request, 200, archive), nil
		default:
			t.Errorf("unexpected destination; fixture never uses the network: %s", request.URL)
			return nil, errors.New("unexpected destination")
		}
	})})
}

func TestParseGitHubRequest(t *testing.T) {
	tests := []struct {
		request Request
		want    githubLocation
	}{
		{Request{URL: "https://github.com/owner/repo"}, githubLocation{"owner", "repo", "HEAD", ""}},
		{Request{URL: "https://GITHUB.com/Owner/Repo.git/"}, githubLocation{"Owner", "Repo", "HEAD", ""}},
		{Request{URL: "https://github.com/owner/repo", Ref: "release/v2", Path: "skills/foo/"}, githubLocation{"owner", "repo", "release/v2", "skills/foo"}},
		{Request{URL: "https://github.com/owner/repo/tree/main"}, githubLocation{"owner", "repo", "main", ""}},
		{Request{URL: "https://github.com/owner/repo/tree/main/skills/foo"}, githubLocation{"owner", "repo", "main", "skills/foo"}},
		{Request{URL: "https://github.com/owner/repo/tree/main/skills/foo", Path: "other"}, githubLocation{"owner", "repo", "main", "other"}},
		{Request{URL: "https://github.com/owner/repo/tree/main/skills/foo", Path: "."}, githubLocation{"owner", "repo", "main", "."}},
		{Request{URL: "https://github.com/owner/repo/blob/main/skills/foo/SKILL.md"}, githubLocation{"owner", "repo", "main", "skills/foo"}},
		{Request{URL: "https://github.com/owner/repo/blob/main/SKILL.md"}, githubLocation{"owner", "repo", "main", "."}},
		{Request{URL: "https://github.com/owner/repo/tree/feature/branch/skills/foo", Ref: "feature/branch"}, githubLocation{"owner", "repo", "feature/branch", "skills/foo"}},
		{Request{URL: "https://github.com/owner/repo/blob/feature/branch/SKILL.md", Ref: "feature/branch"}, githubLocation{"owner", "repo", "feature/branch", "."}},
		{Request{URL: "https://github.com/owner/repo/tree/main/skills/中文"}, githubLocation{"owner", "repo", "main", "skills/中文"}},
		{Request{URL: "https://github.com/owner/repo/tree/main/skills/with%20space"}, githubLocation{"owner", "repo", "main", "skills/with space"}},
	}
	for _, tt := range tests {
		t.Run(tt.request.URL+tt.request.Ref+tt.request.Path, func(t *testing.T) {
			got, err := parseGitHubRequest(tt.request)
			if err != nil || got != tt.want {
				t.Fatalf("parse=%#v, %v; want %#v", got, err, tt.want)
			}
		})
	}
}

func TestGitHubRejectsUnsafeURLsWithoutRequests(t *testing.T) {
	called := false
	client := NewGitHubClientWithHTTPClient(&http.Client{Transport: fixtureTransport(func(*http.Request) (*http.Response, error) {
		called = true
		return nil, errors.New("must not fetch invalid input")
	})})
	bad := []Request{
		{URL: "http://github.com/owner/repo"}, {URL: "file:///etc/passwd"}, {URL: "https://127.0.0.1/owner/repo"},
		{URL: "https://github.com.evil.test/owner/repo"}, {URL: "https://api.github.com/owner/repo"},
		{URL: "https://user:secret@github.com/owner/repo"}, {URL: "https://github.com:443/owner/repo"},
		{URL: "https://github.com/owner/repo?token=secret"}, {URL: "https://github.com/owner/repo?"},
		{URL: "https://github.com/owner/repo#fragment"}, {URL: "https://github.com/owner/repo#"},
		{URL: " https://github.com/owner/repo"}, {URL: "https://github.com/owner"},
		{URL: "https://github.com/owner/repo/issues/1"}, {URL: "https://github.com/owner/repo/tree"},
		{URL: "https://github.com/owner/repo/blob/main/README.md"},
		{URL: "https://github.com/owner/repo/blob/main/README.md", Path: "skills/foo"},
		{URL: "https://github.com/owner/repo/tree/main/../escape"},
		{URL: "https://github.com/owner/repo/tree/main/%2e%2e/escape"},
		{URL: "https://github.com/owner/repo/tree/main/%252e%252e/escape"},
		{URL: "https://github.com/owner/repo/tree/main/a%2fb"},
		{URL: "https://github.com/owner/repo/tree/main/a%5cb"},
		{URL: "https://github.com/owner/repo/tree/main/a//b"},
		{URL: "https://github.com/owner/repo/tree/main/a/./b"},
		{URL: "https://github.com/owner/repo/tree/main/a%00b"},
		{URL: "https://github.com//owner/repo"},
		{URL: "https://github.com/owner/repo/tree/main/skill", Ref: "other"},
		{URL: "https://github.com/owner/repo", Ref: "../main"},
		{URL: "https://github.com/owner/repo", Ref: "bad ref"},
		{URL: "https://github.com/owner/repo", Ref: "main\n"},
		{URL: "https://github.com/owner/repo", Ref: "main~1"},
		{URL: "https://github.com/owner/repo", Ref: strings.Repeat("x", 1025)},
		{URL: "https://github.com/owner/repo", Path: "../escape"},
		{URL: "https://github.com/owner/repo", Path: `C:\escape`},
	}
	for i, req := range bad {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			if _, err := client.Inspect(context.Background(), req); err == nil {
				t.Fatalf("invalid GitHub input accepted: %#v", req)
			}
		})
	}
	if called {
		t.Fatal("invalid URL made an outbound request")
	}
}

func TestGitHubBlobImportsFullDirectoryAndPinnedPreview(t *testing.T) {
	script := []byte("#!/bin/sh\nprintf 'never execute this fixture'\n")
	archive := fixtureZIP(t,
		zipFixtureFile{"repo-" + fixtureSHA + "/README.md", []byte("repository"), 0},
		zipFixtureFile{"repo-" + fixtureSHA + "/skills/foo/SKILL.md", fixtureManifest, 0},
		zipFixtureFile{"repo-" + fixtureSHA + "/skills/foo/scripts/run.sh", script, 0o755},
		zipFixtureFile{"repo-" + fixtureSHA + "/skills/foo/assets/icon.bin", []byte{0, 0xff}, 0},
		zipFixtureFile{"repo-" + fixtureSHA + "/skills/other/SKILL.md", fixtureManifest, 0},
	)
	var requests []string
	client := fixtureGitHubClient(t, archive, &requests)
	preview, err := client.Inspect(context.Background(), Request{URL: "https://github.com/owner/repo/blob/main/skills/foo/SKILL.md"})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Candidates) != 1 || preview.Source.Kind != "github" || preview.Source.URL != "https://github.com/owner/repo" || preview.Source.Ref != "main" || preview.Source.Commit != fixtureSHA || preview.Source.Path != "skills/foo" {
		t.Fatalf("unpinned/incomplete provenance: %#v", preview)
	}
	pkg, err := client.Import(context.Background(), Request{URL: preview.Source.URL, Ref: preview.Source.Commit, Path: preview.Candidates[0].Path})
	if err != nil {
		t.Fatal(err)
	}
	if len(pkg.Files) != 3 || pkg.Source.Commit != fixtureSHA || pkg.Source.Path != "skills/foo" {
		t.Fatalf("wrong directory imported: %#v", pkg)
	}
	if pkg.Files[2].Path != "scripts/run.sh" || !bytes.Equal(pkg.Files[2].Content, script) || pkg.Files[2].Mode != 0o755 {
		t.Fatalf("script data/mode not preserved: %#v", pkg.Files[2])
	}
	wantRequests := []string{
		"https://api.github.com/repos/owner/repo/commits/main",
		"https://codeload.github.com/owner/repo/zip/" + fixtureSHA,
		"https://api.github.com/repos/owner/repo/commits/" + fixtureSHA,
		"https://codeload.github.com/owner/repo/zip/" + fixtureSHA,
	}
	if !reflect.DeepEqual(requests, wantRequests) {
		t.Fatalf("requests=%v; want %v", requests, wantRequests)
	}
}

func TestGitHubSlashRefAndRepositoryFallback(t *testing.T) {
	archive := fixtureZIP(t, zipFixtureFile{"repo-" + fixtureSHA + "/SKILL.md", []byte("# Instructions"), 0})
	var requests []string
	client := fixtureGitHubClient(t, archive, &requests)
	pkg, err := client.Import(context.Background(), Request{URL: "https://github.com/owner/repo/tree/feature/topic", Ref: "feature/topic"})
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Candidate.Name != "repo" || pkg.Source.Path != "." || pkg.Source.Ref != "feature/topic" {
		t.Fatalf("wrong root fallback or slash-ref source: %#v", pkg)
	}
	if requests[0] != "https://api.github.com/repos/owner/repo/commits/feature%2Ftopic" {
		t.Fatalf("ref was not escaped as one API path parameter: %q", requests[0])
	}
}

func assertSourceStatus(t *testing.T, err error, want int) {
	t.Helper()
	var source *SourceError
	if !errors.As(err, &source) || source.StatusCode() != want || source.Error() == "" {
		t.Fatalf("error=%v (%T), want SourceError status %d", err, err, want)
	}
}

func TestGitHubHTTPStatusClassification(t *testing.T) {
	for _, tt := range []struct {
		status  int
		headers http.Header
		body    string
		want    int
	}{
		{404, nil, "private repository detail", 404},
		{429, nil, "rate limit", 429},
		{403, http.Header{"X-Ratelimit-Remaining": {"0"}}, "", 429},
		{403, http.Header{"Retry-After": {"60"}}, "", 429},
		{403, nil, `{"message":"You have exceeded a secondary rate limit"}`, 429},
		{403, nil, "DO NOT EXPOSE UPSTREAM", 403},
		{401, nil, "DO NOT EXPOSE UPSTREAM", 403},
		{408, nil, "timeout", 504},
		{504, nil, "timeout", 504},
		{500, nil, "DO NOT EXPOSE UPSTREAM", 502},
		{503, nil, "DO NOT EXPOSE UPSTREAM", 502},
		{302, http.Header{"Location": {"https://evil.test/archive.zip"}}, "redirect", 502},
		{307, http.Header{"Location": {"http://127.0.0.1/private"}}, "redirect", 502},
	} {
		t.Run(fmt.Sprintf("%d-%d-%s", tt.status, tt.want, tt.body), func(t *testing.T) {
			calls := 0
			client := NewGitHubClientWithHTTPClient(&http.Client{Transport: fixtureTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				response := fixtureResponse(request, tt.status, []byte(tt.body))
				if tt.headers != nil {
					response.Header = tt.headers
				}
				return response, nil
			})})
			_, err := client.Inspect(context.Background(), Request{URL: "https://github.com/owner/repo"})
			assertSourceStatus(t, err, tt.want)
			if calls != 1 {
				t.Fatalf("unexpected additional request/redirect: %d", calls)
			}
			if strings.Contains(err.Error(), "DO NOT EXPOSE UPSTREAM") {
				t.Fatal("upstream body leaked into public error")
			}
		})
	}
}

func TestGitHubMalformedCommitResponses(t *testing.T) {
	for _, body := range []string{"not json", `null`, `[]`, `{}`, `{"sha":123}`, `{"sha":"bad"}`, `{"sha":"` + fixtureSHA + `"} {}`, "\xff"} {
		client := NewGitHubClientWithHTTPClient(&http.Client{Transport: fixtureTransport(func(request *http.Request) (*http.Response, error) {
			return fixtureResponse(request, 200, []byte(body)), nil
		})})
		_, err := client.Inspect(context.Background(), Request{URL: "https://github.com/owner/repo"})
		assertSourceStatus(t, err, 502)
	}
	client := NewGitHubClientWithHTTPClient(&http.Client{Transport: fixtureTransport(func(request *http.Request) (*http.Response, error) {
		return fixtureResponse(request, 200, []byte(`{"sha":"`+fixtureSHA+`"}`)), nil
	})})
	_, err := client.Inspect(context.Background(), Request{URL: "https://github.com/owner/repo", Ref: strings.Repeat("a", 40)})
	assertSourceStatus(t, err, 502)
}

func TestGitHubResponseLimitsAndEncoding(t *testing.T) {
	for _, tt := range []struct {
		name       string
		archive    bool
		lengthOnly bool
		encoding   string
		want       int
	}{
		{"commit-header-limit", false, true, "", 502},
		{"archive-header-limit", true, true, "", 413},
		{"commit-stream-limit", false, false, "", 502},
		{"archive-stream-limit", true, false, "", 413},
		{"unexpected-encoding", false, false, "gzip", 502},
	} {
		t.Run(tt.name, func(t *testing.T) {
			limit := int64(maxCommitResponseBytes)
			if tt.archive {
				limit = maxArchiveBytes
			}
			body := &countingZeroReader{remaining: limit + 100}
			client := NewGitHubClientWithHTTPClient(&http.Client{Transport: fixtureTransport(func(request *http.Request) (*http.Response, error) {
				response := fixtureResponse(request, 200, nil)
				response.Body = body
				response.ContentLength = -1
				if tt.lengthOnly {
					response.ContentLength = limit + 1
				}
				if tt.encoding != "" {
					response.Header.Set("Content-Encoding", tt.encoding)
				}
				return response, nil
			})})
			target := "https://api.github.com/repos/owner/repo/commits/HEAD"
			if tt.archive {
				target = "https://codeload.github.com/owner/repo/zip/" + fixtureSHA
			}
			_, err := client.get(context.Background(), target, limit, tt.archive)
			assertSourceStatus(t, err, tt.want)
			if !body.closed || body.read > limit+1 {
				t.Fatalf("response was not closed or bounded: %#v", body)
			}
			if (tt.lengthOnly || tt.encoding != "") && body.read != 0 {
				t.Fatal("body consumed after unsafe response headers")
			}
		})
	}
}

type countingZeroReader struct {
	remaining int64
	read      int64
	closed    bool
}

func (r *countingZeroReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := min(int64(len(p)), r.remaining)
	clear(p[:n])
	r.remaining -= n
	r.read += n
	return int(n), nil
}

func (r *countingZeroReader) Close() error { r.closed = true; return nil }

type fixtureTimeoutError struct{}

func (fixtureTimeoutError) Error() string   { return "fixture timeout" }
func (fixtureTimeoutError) Timeout() bool   { return true }
func (fixtureTimeoutError) Temporary() bool { return true }

func TestGitHubTransportCancellationAndTimeout(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
	}{
		{errors.New("fixture transport failure"), 502},
		{context.Canceled, 499}, {context.DeadlineExceeded, 504}, {fixtureTimeoutError{}, 504},
	} {
		client := NewGitHubClientWithHTTPClient(&http.Client{Transport: fixtureTransport(func(*http.Request) (*http.Response, error) {
			return nil, tt.err
		})})
		_, err := client.Inspect(context.Background(), Request{URL: "https://github.com/owner/repo"})
		assertSourceStatus(t, err, tt.status)
		if !errors.Is(err, tt.err) {
			t.Fatalf("transport cause lost: %v", err)
		}
	}
	calls := 0
	client := NewGitHubClientWithHTTPClient(&http.Client{Transport: fixtureTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("should not run")
	})})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.Import(ctx, Request{URL: "https://github.com/owner/repo"})
	assertSourceStatus(t, err, 499)
	deadline, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	_, err = client.Inspect(deadline, Request{URL: "https://github.com/owner/repo"})
	assertSourceStatus(t, err, 504)
	if calls != 0 {
		t.Fatalf("canceled request reached transport %d times", calls)
	}
}

type fixtureCookieJar struct{ calls int }

func (j *fixtureCookieJar) SetCookies(*url.URL, []*http.Cookie) { j.calls++ }
func (j *fixtureCookieJar) Cookies(*url.URL) []*http.Cookie {
	j.calls++
	return []*http.Cookie{{Name: "secret-session", Value: "do-not-send"}}
}

func TestGitHubDoesNotInheritCookiesOrRedirectPolicy(t *testing.T) {
	jar := &fixtureCookieJar{}
	redirects := 0
	original := &http.Client{
		Timeout: time.Hour, Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { redirects++; return nil },
		Transport: fixtureTransport(func(request *http.Request) (*http.Response, error) {
			if request.Header.Get("Cookie") != "" || request.Header.Get("Authorization") != "" {
				t.Fatal("ambient credentials transmitted")
			}
			response := fixtureResponse(request, 302, nil)
			response.Header.Set("Location", "https://evil.test/private")
			response.Header.Set("Set-Cookie", "session=secret")
			return response, nil
		}),
	}
	client := NewGitHubClientWithHTTPClient(original)
	_, err := client.Inspect(context.Background(), Request{URL: "https://github.com/owner/repo"})
	assertSourceStatus(t, err, 502)
	if jar.calls != 0 || redirects != 0 || original.Timeout != time.Hour || original.Jar != jar || client.httpClient.Timeout != githubTimeout {
		t.Fatalf("caller client mutated or inherited unsafe configuration: jar=%d redirects=%d", jar.calls, redirects)
	}
}

func TestGitHubInvalidArchivesRemainValidationErrors(t *testing.T) {
	for _, raw := range [][]byte{[]byte("not a ZIP"), fixtureZIP(t, zipFixtureFile{"SKILL.md", []byte("---\nname: [invalid]\n---\nBody"), 0})} {
		client := fixtureGitHubClient(t, raw, nil)
		_, err := client.Import(context.Background(), Request{URL: "https://github.com/owner/repo"})
		var source *SourceError
		if err == nil || errors.As(err, &source) {
			t.Fatalf("archive/metadata error must remain input validation: %v", err)
		}
	}
}
