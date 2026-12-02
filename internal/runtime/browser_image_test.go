package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// fakeDocker is a strict stand-in for the docker CLI: it serves image inspect
// from files, records every call, and fails anything the tests did not set up.
// The broad fixture in docker_cases_test.go answers "ok" for unknown commands,
// which cannot tell a missing image from a valid label.
type fakeDocker struct {
	state string
	log   string
}

func installFakeDocker(t *testing.T) *fakeDocker {
	t.Helper()
	bin := t.TempDir()
	f := &fakeDocker{state: t.TempDir(), log: filepath.Join(t.TempDir(), "calls.log")}
	script := `#!/bin/sh
set -u
printf '%s\n' "$*" >> "${CVR_FAKE_LOG:?}"
state="${CVR_FAKE_DIR:?}"
key() { printf '%s' "$1" | tr '/:' '__'; }
case "${1-}" in
  image)
    case "${2-}" in
      inspect)
        file="$state/images/$(key "${3-}")"
        if [ ! -f "$file" ]; then printf 'Error: No such image: %s\n' "${3-}" >&2; exit 1; fi
        cat "$file"; exit 0 ;;
    esac
    printf 'unsupported image subcommand: %s\n' "${2-}" >&2; exit 1 ;;
  pull)
    if [ -f "$state/pull_fail_$(key "${2-}")" ]; then printf 'pull denied\n' >&2; exit 1; fi
    pending="$state/pull_creates_$(key "${2-}")"
    if [ -f "$pending" ]; then mkdir -p "$state/images"; cp "$pending" "$state/images/$(key "${2-}")"; fi
    exit 0 ;;
  build)
    if [ -f "$state/build_fail" ]; then printf 'build failed\n' >&2; exit 1; fi
    tag=; prev=
    for arg in "$@"; do
      if [ "$prev" = "-t" ]; then tag="$arg"; fi
      prev="$arg"
    done
    mkdir -p "$state/images"
    cp "$state/build_image.json" "$state/images/$(key "$tag")"
    exit 0 ;;
  inspect)
    if [ -f "$state/container" ]; then cat "$state/container"; exit 0; fi
    printf 'Error: No such object\n' >&2; exit 1 ;;
  exec|rm|run|ps) exit 0 ;;
esac
printf 'unsupported command: %s\n' "${1-}" >&2
exit 1
`
	path := filepath.Join(bin, "docker")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CVR_FAKE_LOG", f.log)
	t.Setenv("CVR_FAKE_DIR", f.state)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Every case must start from a clean selection, including the platform
	// image the surrounding test run may export.
	t.Setenv("AGENTFLOW_BROWSER_IMAGE", "")
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "")
	t.Setenv("AGENTFLOW_BROWSER_NPM_REGISTRY", "")
	return f
}

func (f *fakeDocker) write(t *testing.T, name, body string) {
	t.Helper()
	path := filepath.Join(f.state, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fakeImageKey(name string) string {
	return strings.NewReplacer("/", "_", ":", "_").Replace(name)
}

// addImage makes the image resolvable, optionally advertising the bundle.
func (f *fakeDocker) addImage(t *testing.T, name, id string, bundled bool) {
	t.Helper()
	labels := "null"
	if bundled {
		labels = `{"` + BrowserCapabilityLabel + `":"` + BrowserCapabilityBundled + `"}`
	}
	f.write(t, filepath.Join("images", fakeImageKey(name)),
		`[{"Id":"`+id+`","Config":{"Labels":`+labels+`}}]`)
}

func (f *fakeDocker) addRawImage(t *testing.T, name, body string) {
	t.Helper()
	f.write(t, filepath.Join("images", fakeImageKey(name)), body)
}

// pullCreates makes the next pull of name materialise that image locally.
func (f *fakeDocker) pullCreates(t *testing.T, name, id string, bundled bool) {
	t.Helper()
	labels := "null"
	if bundled {
		labels = `{"` + BrowserCapabilityLabel + `":"` + BrowserCapabilityBundled + `"}`
	}
	f.write(t, "pull_creates_"+fakeImageKey(name),
		`[{"Id":"`+id+`","Config":{"Labels":`+labels+`}}]`)
}

func (f *fakeDocker) failPull(t *testing.T, name string) {
	t.Helper()
	f.write(t, "pull_fail_"+fakeImageKey(name), "")
}

func (f *fakeDocker) failBuild(t *testing.T) {
	t.Helper()
	f.write(t, "build_fail", "")
}

func (f *fakeDocker) builtImage(t *testing.T, id string, bundled bool) {
	t.Helper()
	labels := "null"
	if bundled {
		labels = `{"` + BrowserCapabilityLabel + `":"` + BrowserCapabilityBundled + `"}`
	}
	f.write(t, "build_image.json", `[{"Id":"`+id+`","Config":{"Labels":`+labels+`}}]`)
}

func (f *fakeDocker) containerState(t *testing.T, line string) {
	t.Helper()
	f.write(t, "container", line)
}

func (f *fakeDocker) calls(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(f.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func (f *fakeDocker) assertNoCall(t *testing.T, prefix string) {
	t.Helper()
	for _, call := range f.calls(t) {
		if strings.HasPrefix(call, prefix) {
			t.Fatalf("unexpected docker call %q (all: %v)", call, f.calls(t))
		}
	}
}

func (f *fakeDocker) findCall(t *testing.T, prefix string) string {
	t.Helper()
	for _, call := range f.calls(t) {
		if strings.HasPrefix(call, prefix) {
			return call
		}
	}
	t.Fatalf("no docker call with prefix %q (all: %v)", prefix, f.calls(t))
	return ""
}

func (f *fakeDocker) imageCall(t *testing.T, name string) string {
	t.Helper()
	return f.findCall(t, "image inspect "+name)
}

// TestBrowserImageSpecPrefersExplicitImage covers the first selection rule:
// an explicit image wins, is trimmed, and is not pulled when it is local.
func TestBrowserImageSpecPrefersExplicitImage(t *testing.T) {
	fake := installFakeDocker(t)
	fake.addImage(t, "explicit-browser", "sha256:explicit", true)
	fake.addImage(t, "platform-image", "sha256:platform", true)
	t.Setenv("AGENTFLOW_BROWSER_IMAGE", "  explicit-browser  ")
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "platform-image")

	spec, err := ensureBrowserImageSpec(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if spec.name != "explicit-browser" || spec.id != "sha256:explicit" || !spec.bundled() {
		t.Fatalf("spec=%+v", spec)
	}
	fake.assertNoCall(t, "pull ")
	fake.assertNoCall(t, "build ")
	fake.imageCall(t, "explicit-browser")
}

// TestBrowserImageSpecPullsMissingExplicitImage covers a missing explicit image
// and the difference between a bundled and a plain custom image.
func TestBrowserImageSpecPullsMissingExplicitImage(t *testing.T) {
	for _, tc := range []struct {
		name       string
		bundled    bool
		entrypoint string
	}{
		{name: "bundled override", bundled: true, entrypoint: BrowserBundledEntrypoint},
		{name: "custom image keeps its entrypoint", bundled: false, entrypoint: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := installFakeDocker(t)
			fake.pullCreates(t, "remote-browser", "sha256:pulled", tc.bundled)
			t.Setenv("AGENTFLOW_BROWSER_IMAGE", "remote-browser")

			spec, err := ensureBrowserImageSpec(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if spec.id != "sha256:pulled" || spec.entrypoint != tc.entrypoint {
				t.Fatalf("spec=%+v", spec)
			}
			fake.findCall(t, "pull remote-browser")
			// The label is only knowable after the pull.
			fake.imageCall(t, "remote-browser")
			fake.assertNoCall(t, "build ")
		})
	}
}

// TestBrowserImageSpecReusesLocalIsolatedImage covers the second rule: the
// platform image is reused only when this daemon holds it with the label.
func TestBrowserImageSpecReusesLocalIsolatedImage(t *testing.T) {
	fake := installFakeDocker(t)
	fake.addImage(t, "platform-image", "sha256:platform", true)
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "platform-image")

	spec, err := ensureBrowserImageSpec(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if spec.name != "platform-image" || spec.id != "sha256:platform" || !spec.bundled() {
		t.Fatalf("spec=%+v", spec)
	}
	fake.assertNoCall(t, "pull ")
	fake.assertNoCall(t, "build ")
}

// TestBrowserImageSpecFallsBackWithoutPulling covers every reason the platform
// candidate is not usable. The fallback builds its own image and never pulls
// the candidate.
func TestBrowserImageSpecFallsBackWithoutPulling(t *testing.T) {
	cases := []struct {
		name   string
		remote bool
		setup  func(t *testing.T, fake *fakeDocker)
	}{
		{
			name: "local image without the label",
			setup: func(t *testing.T, fake *fakeDocker) {
				fake.addImage(t, "platform-image", "sha256:platform", false)
			},
		},
		{
			name: "local image without labels",
			setup: func(t *testing.T, fake *fakeDocker) {
				fake.addRawImage(t, "platform-image", `[{"Id":"sha256:platform","Config":{"Labels":null}}]`)
			},
		},
		{
			name: "local image with another capability",
			setup: func(t *testing.T, fake *fakeDocker) {
				fake.addRawImage(t, "platform-image",
					`[{"Id":"sha256:platform","Config":{"Labels":{"`+BrowserCapabilityLabel+`":"v0"}}}]`)
			},
		},
		{
			name:  "image is not local",
			setup: func(t *testing.T, fake *fakeDocker) {},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := installFakeDocker(t)
			tc.setup(t, fake)
			t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "platform-image")
			fake.builtImage(t, "sha256:legacy", false)

			spec, err := ensureBrowserImageSpec(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if spec.id != "sha256:legacy" || spec.bundled() || !strings.HasPrefix(spec.name, "agentflow-browser-") {
				t.Fatalf("spec=%+v", spec)
			}
			fake.assertNoCall(t, "pull ")
			fake.findCall(t, "build -t "+spec.name)
		})
	}
}

// TestBrowserImageSpecCachesLegacyImage covers a fallback image that already
// exists locally: no build and no pull.
func TestBrowserImageSpecCachesLegacyImage(t *testing.T) {
	fake := installFakeDocker(t)
	name, err := browserImageName()
	if err != nil {
		t.Fatal(err)
	}
	fake.addImage(t, name, "sha256:cached-legacy", false)

	spec, err := ensureBrowserImageSpec(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if spec.name != name || spec.id != "sha256:cached-legacy" || spec.bundled() {
		t.Fatalf("spec=%+v", spec)
	}
	fake.assertNoCall(t, "build ")
	fake.assertNoCall(t, "pull ")
}

// TestBrowserImageSpecBuildPassesRegistry covers the fallback build arguments.
func TestBrowserImageSpecBuildPassesRegistry(t *testing.T) {
	fake := installFakeDocker(t)
	fake.builtImage(t, "sha256:legacy", false)
	t.Setenv("AGENTFLOW_BROWSER_NPM_REGISTRY", "https://registry.example")

	spec, err := ensureBrowserImageSpec(context.Background(), nil)
	if err != nil || !strings.HasPrefix(spec.name, "agentflow-browser-") {
		t.Fatalf("spec=%+v err=%v", spec, err)
	}
	build := fake.findCall(t, "build -t "+spec.name)
	if !strings.Contains(build, "--build-arg NPM_REGISTRY=https://registry.example") {
		t.Fatalf("build args: %s", build)
	}
}

// TestBrowserImageSpecReportsPreparation covers telemetry: a cached image says
// nothing, a preparation announces itself once.
func TestBrowserImageSpecReportsPreparation(t *testing.T) {
	fake := installFakeDocker(t)
	fake.addImage(t, "explicit-browser", "sha256:explicit", true)
	t.Setenv("AGENTFLOW_BROWSER_IMAGE", "explicit-browser")
	var quiet []domain.TelemetryEvent
	sink := func(event domain.TelemetryEvent) { quiet = append(quiet, event) }
	if _, err := ensureBrowserImageSpec(context.Background(), sink); err != nil {
		t.Fatal(err)
	}
	if len(quiet) != 0 {
		t.Fatalf("cached image announced preparation: %+v", quiet)
	}

	fake.pullCreates(t, "remote-browser", "sha256:pulled", true)
	t.Setenv("AGENTFLOW_BROWSER_IMAGE", "remote-browser")
	var events []domain.TelemetryEvent
	sink = func(event domain.TelemetryEvent) { events = append(events, event) }
	if _, err := ensureBrowserImageSpec(context.Background(), sink); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Name != "browser.prepare" || events[0].Phase != "start" {
		t.Fatalf("events=%+v", events)
	}
}

// TestBrowserImageSpecFailsWithoutFallback covers failures that must surface
// instead of silently choosing another image.
func TestBrowserImageSpecFailsWithoutFallback(t *testing.T) {
	t.Run("pull fails", func(t *testing.T) {
		fake := installFakeDocker(t)
		fake.failPull(t, "remote-browser")
		t.Setenv("AGENTFLOW_BROWSER_IMAGE", "remote-browser")
		if _, err := ensureBrowserImageSpec(context.Background(), nil); err == nil {
			t.Fatal("pull failure accepted")
		}
		fake.assertNoCall(t, "build ")
	})
	t.Run("build fails", func(t *testing.T) {
		fake := installFakeDocker(t)
		fake.failBuild(t)
		if _, err := ensureBrowserImageSpec(context.Background(), nil); err == nil {
			t.Fatal("build failure accepted")
		}
		fake.assertNoCall(t, "pull ")
	})
	t.Run("cancelled context", func(t *testing.T) {
		fake := installFakeDocker(t)
		fake.builtImage(t, "sha256:legacy", false)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := ensureBrowserImageSpec(ctx, nil); err == nil {
			t.Fatal("cancelled preparation accepted")
		}
		fake.assertNoCall(t, "pull ")
	})
	t.Run("malformed image json", func(t *testing.T) {
		fake := installFakeDocker(t)
		fake.addRawImage(t, "explicit-browser", "not json")
		t.Setenv("AGENTFLOW_BROWSER_IMAGE", "explicit-browser")
		if _, err := ensureBrowserImageSpec(context.Background(), nil); err == nil {
			t.Fatal("malformed inspect accepted")
		}
	})
	t.Run("empty image id", func(t *testing.T) {
		fake := installFakeDocker(t)
		fake.addRawImage(t, "explicit-browser", `[{"Id":"","Config":{"Labels":null}}]`)
		t.Setenv("AGENTFLOW_BROWSER_IMAGE", "explicit-browser")
		if _, err := ensureBrowserImageSpec(context.Background(), nil); err == nil {
			t.Fatal("empty image id accepted")
		}
	})
	t.Run("no images returned", func(t *testing.T) {
		fake := installFakeDocker(t)
		fake.addRawImage(t, "explicit-browser", `[]`)
		t.Setenv("AGENTFLOW_BROWSER_IMAGE", "explicit-browser")
		if _, err := ensureBrowserImageSpec(context.Background(), nil); err == nil {
			t.Fatal("empty inspect result accepted")
		}
	})
}

// TestEnsureBrowserStartsBundledSidecar covers the launch arguments of a
// bundled image: the entrypoint override precedes the immutable image ID and
// every existing sandbox setting survives.
func TestEnsureBrowserStartsBundledSidecar(t *testing.T) {
	fake := installFakeDocker(t)
	workspace := t.TempDir()
	fake.addImage(t, "platform-image", "sha256:platform", true)
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "platform-image")
	sb := &dockerSandbox{name: "box", workspace: workspace, started: true}

	server, err := sb.ensureBrowser(context.Background(), "run-1", nil)
	if err != nil || server.Transport != "http" {
		t.Fatalf("server=%+v err=%v", server, err)
	}
	run := fake.findCall(t, "run -d --name box-browser")
	for _, want := range []string{
		"--init",
		"--label " + browserRunLabel + "=run-1",
		"--label " + browserOwnerLabel + "=box",
		"--network container:box",
		"--cap-drop=ALL",
		"--security-opt no-new-privileges",
		"--shm-size 512m",
		"-v " + workspace + ":/workspace",
		"-w /workspace",
		"-e AGENTFLOW_BROWSER_OUTPUT=/workspace/.agentflow/browser",
		"--pull=never",
		"--entrypoint " + BrowserBundledEntrypoint,
	} {
		if !strings.Contains(run, want) {
			t.Fatalf("run args missing %q: %s", want, run)
		}
	}
	if !strings.HasSuffix(run, " sha256:platform") {
		t.Fatalf("image ID must be the last argument: %s", run)
	}
	if strings.Index(run, "--entrypoint") > strings.Index(run, "sha256:platform") {
		t.Fatalf("entrypoint override must precede the image: %s", run)
	}
}

// TestEnsureBrowserReuseByImageID covers the reuse decision: the container's
// image ID, not the tag it came from, decides whether it is current.
func TestEnsureBrowserReuseByImageID(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  string
		reused bool
	}{
		{name: "same image and run", state: "true|sha256:platform|run-1", reused: true},
		{name: "stopped container", state: "false|sha256:platform|run-1", reused: false},
		{name: "another run", state: "true|sha256:platform|run-2", reused: false},
		{name: "image rebuilt under the same tag", state: "true|sha256:older|run-1", reused: false},
		{name: "missing container", state: "", reused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := installFakeDocker(t)
			fake.addImage(t, "platform-image", "sha256:platform", true)
			t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "platform-image")
			if tc.state != "" {
				fake.containerState(t, tc.state)
			}
			sb := &dockerSandbox{name: "box", workspace: t.TempDir(), started: true}
			if _, err := sb.ensureBrowser(context.Background(), "run-1", nil); err != nil {
				t.Fatal(err)
			}
			calls := strings.Join(fake.calls(t), "\n")
			if started := strings.Contains(calls, "run -d --name box-browser"); started == tc.reused {
				t.Fatalf("reused=%v but run present=%v\n%s", tc.reused, started, calls)
			}
		})
	}
}

// TestEnsureBrowserKeepsCustomEntrypoint covers an unmarked custom image: the
// sidecar keeps that image's own entrypoint.
func TestEnsureBrowserKeepsCustomEntrypoint(t *testing.T) {
	fake := installFakeDocker(t)
	fake.addImage(t, "custom-browser", "sha256:custom", false)
	t.Setenv("AGENTFLOW_BROWSER_IMAGE", "custom-browser")
	sb := &dockerSandbox{name: "box", workspace: t.TempDir(), started: true}

	if _, err := sb.ensureBrowser(context.Background(), "run-1", nil); err != nil {
		t.Fatal(err)
	}
	run := fake.findCall(t, "run -d --name box-browser")
	if strings.Contains(run, "--entrypoint") {
		t.Fatalf("custom image entrypoint overridden: %s", run)
	}
	if !strings.HasSuffix(run, " sha256:custom") {
		t.Fatalf("image ID must be the last argument: %s", run)
	}
}

// TestEnsureBrowserImageReturnsName covers the exported interface: pre-warming
// still returns the image name, not the ID the sidecar pins.
func TestEnsureBrowserImageReturnsName(t *testing.T) {
	fake := installFakeDocker(t)
	fake.addImage(t, "platform-image", "sha256:platform", true)
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "platform-image")
	name, err := EnsureBrowserImage(context.Background())
	if err != nil || name != "platform-image" {
		t.Fatalf("name=%q err=%v", name, err)
	}
}
