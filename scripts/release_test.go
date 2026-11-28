package scripts

import (
	"bytes"
	"embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/m4rii0/rdtui/internal/update"
	"go.yaml.in/yaml/v3"
)

//go:embed release-*.sh
var releaseScripts embed.FS

type releaseFixture struct {
	t   *testing.T
	dir string
	env []string
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("release automation runs in Bash on Linux")
	}
	for _, tool := range []string{"git", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("release tests require %s: %v", tool, err)
		}
	}
	f := &releaseFixture{t: t, dir: t.TempDir()}
	if err := os.CopyFS(filepath.Join(f.dir, "scripts"), releaseScripts); err != nil {
		t.Fatal(err)
	}
	f.git("init", "--quiet")
	f.git("-c", "user.name=Release Test", "-c", "user.email=test@example.com",
		"commit", "--quiet", "--allow-empty", "-m", "fixture")
	return f
}

func (f *releaseFixture) command(name string, args ...string) *exec.Cmd {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), name, args...)
	cmd.Dir = f.dir
	cmd.Env = append(os.Environ(), f.env...)
	return cmd
}

func (f *releaseFixture) git(args ...string) string {
	f.t.Helper()
	// Fixture commits/tags must never invoke a developer's configured signer.
	args = append([]string{"-c", "commit.gpgSign=false", "-c", "tag.gpgSign=false"}, args...)
	out, err := f.command("git", args...).CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *releaseFixture) write(path, content string, mode os.FileMode) {
	f.t.Helper()
	path = filepath.Join(f.dir, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *releaseFixture) read(path string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, path))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func TestReleaseFixtureIgnoresGitSigning(t *testing.T) {
	// Developer signing preferences must not require credentials for fixtures.
	t.Setenv("GIT_CONFIG_COUNT", "3")
	t.Setenv("GIT_CONFIG_KEY_0", "commit.gpgSign")
	t.Setenv("GIT_CONFIG_VALUE_0", "true")
	t.Setenv("GIT_CONFIG_KEY_1", "tag.gpgSign")
	t.Setenv("GIT_CONFIG_VALUE_1", "true")
	t.Setenv("GIT_CONFIG_KEY_2", "gpg.program")
	t.Setenv("GIT_CONFIG_VALUE_2", filepath.Join(t.TempDir(), "no-signer"))
	f := newReleaseFixture(t)
	f.git("tag", "v1.2.3")
	if got := f.git("tag", "--list"); got != "v1.2.3" {
		t.Fatalf("fixture tag = %q", got)
	}
}

func TestReleaseVersion(t *testing.T) {
	tests := []struct {
		name    string
		tags    []string
		bump    string
		channel string
		want    string
	}{
		{"initial stable", nil, "patch", "stable", "v0.0.1"},
		{"initial rc", nil, "patch", "rc", "v0.0.1-rc.1"},
		{"patch", []string{"v1.2.3"}, "patch", "stable", "v1.2.4"},
		{"minor", []string{"v1.2.3"}, "minor", "stable", "v1.3.0"},
		{"major", []string{"v1.2.3"}, "major", "stable", "v2.0.0"},
		{"numeric stable order", []string{"v1.9.99", "v1.10.0", "v1.2.10"}, "patch", "stable", "v1.10.1"},
		{"patch rc", []string{"v1.2.3"}, "patch", "rc", "v1.2.4-rc.1"},
		{"minor rc", []string{"v1.2.3"}, "minor", "rc", "v1.3.0-rc.1"},
		{"major rc", []string{"v1.2.3"}, "major", "rc", "v2.0.0-rc.1"},
		{"numeric rc order", []string{"v1.2.3", "v1.3.0-rc.2", "v1.3.0-rc.9"}, "minor", "rc", "v1.3.0-rc.10"},
		{"rc gaps", []string{"v1.2.3", "v1.3.0-rc.1", "v1.3.0-rc.12"}, "minor", "rc", "v1.3.0-rc.13"},
		{"other targets", []string{"v1.2.3", "v1.2.4-rc.8", "v2.0.0-rc.99"}, "minor", "rc", "v1.3.0-rc.1"},
		{"stable after rcs", []string{"v1.2.3", "v1.3.0-rc.1", "v1.3.0-rc.12"}, "minor", "stable", "v1.3.0"},
		{"unrelated tags", []string{"nightly", "v9.0.0-rc.99"}, "patch", "stable", "v0.0.1"},
		{"malformed tags", []string{"release-99", "v9.0", "v8.0.0-beta.1", "v7.0.0+build", "v06.0.0",
			"v1.3.0-rc.0", "v1.3.0-rc.01", "v1.3.0-rc.99.extra", "v1.2.3"}, "minor", "rc", "v1.3.0-rc.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newReleaseFixture(t)
			for _, tag := range tt.tags {
				f.git("tag", tag)
			}
			before := f.git("tag", "--list")
			cmd := f.command("bash", "scripts/release-version.sh", tt.bump, tt.channel)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil || string(out) != tt.want+"\n" || stderr.Len() != 0 {
				t.Fatalf("calculate: stdout=%q stderr=%q err=%v; want %q", out, stderr.String(), err, tt.want)
			}
			if after := f.git("tag", "--list"); after != before {
				t.Fatalf("calculator mutated tags: before=%q after=%q", before, after)
			}
		})
	}
}

func TestReleaseVersionRejectsInvalidArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"patch"}, {"patch", "rc", "extra"}, {"invalid", "rc"}, {"minor", "beta"}, {"", "stable"}} {
		t.Run(strings.Join(args, "/"), func(t *testing.T) {
			f := newReleaseFixture(t)
			cmd := f.command("bash", append([]string{"scripts/release-version.sh"}, args...)...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err == nil || len(out) != 0 || !strings.Contains(stderr.String(), "Usage:") {
				t.Fatalf("invalid arguments: stdout=%q stderr=%q err=%v", out, stderr.String(), err)
			}
		})
	}
}

// The runner stops after a failed step. Verify the wiring across the attestation
// boundary as well as exercising the scripts on either side of it.
func TestReleaseWorkflowGatesPublication(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	type policy struct {
		If              string `yaml:"if"`
		ContinueOnError string `yaml:"continue-on-error"`
	}
	type defaults struct {
		Run struct {
			Shell string `yaml:"shell"`
		} `yaml:"run"`
	}
	type step struct {
		policy `yaml:",inline"`
		Run    string `yaml:"run"`
		Uses   string `yaml:"uses"`
		Shell  string `yaml:"shell"`
	}
	type job struct {
		policy   `yaml:",inline"`
		Defaults defaults  `yaml:"defaults"`
		Needs    yaml.Node `yaml:"needs"`
		Steps    []step    `yaml:"steps"`
	}
	var workflow struct {
		Defaults defaults       `yaml:"defaults"`
		Jobs     map[string]job `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}

	requireSuccess := func(scope string, gate policy) {
		t.Helper()
		switch strings.TrimSpace(gate.If) {
		case "", "success()", "${{ success() }}":
		default:
			t.Fatalf("%s must run only after success, got if: %q", scope, gate.If)
		}
		if gate.ContinueOnError != "" && !strings.EqualFold(gate.ContinueOnError, "false") {
			t.Fatalf("%s must stop on failure, got continue-on-error: %q", scope, gate.ContinueOnError)
		}
	}
	requireShell := func(scope, shell string) {
		t.Helper()
		switch shell {
		case "", "bash", "sh":
		default:
			t.Fatalf("%s must use a shell that propagates exit status, got shell: %q", scope, shell)
		}
	}
	requireJob := func(name string, required ...string) job {
		t.Helper()
		j, ok := workflow.Jobs[name]
		if !ok {
			t.Fatalf("missing %s job", name)
		}
		requireSuccess(name, j.policy)
		requireShell(name, j.Defaults.Run.Shell)
		next := 0
		for _, s := range j.Steps {
			// Match exact shell commands and action IDs, not labels or a
			// substring that would also match a command ending in || true.
			key := strings.TrimSpace(s.Run)
			if action, version, ok := strings.Cut(s.Uses, "@"); ok && version != "" {
				key = action
			}
			if !slices.Contains(required, key) {
				continue
			}
			if next >= len(required) || required[next] != key {
				t.Fatalf("%s has an out-of-order or duplicate step: %s", name, key)
			}
			requireSuccess(key, s.policy)
			requireShell(key, s.Shell)
			next++
		}
		if next < len(required) {
			t.Fatalf("%s is missing required steps: %q", name, required[next:])
		}
		return j
	}

	requireShell("workflow", workflow.Defaults.Run.Shell)
	requireJob("prepare", "bash scripts/release-prepare.sh")
	release := requireJob("release", "bash scripts/release-build.sh", "actions/attest", "bash scripts/release-publish.sh")
	var needs []string
	if release.Needs.Kind == yaml.ScalarNode {
		needs = []string{release.Needs.Value}
	} else if err := release.Needs.Decode(&needs); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(needs, "prepare") {
		t.Fatal("release job must depend on the prepare job")
	}
}

func TestReleasePrepareOutputsRC(t *testing.T) {
	f := newReleaseFixture(t)
	f.git("tag", "v1.2.3")
	f.git("tag", "v1.3.0-rc.9")
	f.env = []string{"BUMP=minor", "CHANNEL=rc", "GITHUB_OUTPUT=" + filepath.Join(f.dir, "output"),
		"GITHUB_STEP_SUMMARY=" + filepath.Join(f.dir, "summary")}
	out, err := f.command("bash", "scripts/release-prepare.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("prepare: %v\n%s", err, out)
	}
	if got := f.read("output"); got != "new_version=v1.3.0-rc.10\n" {
		t.Fatalf("version output = %q", got)
	}
	if got := f.read("summary"); !strings.Contains(got, "rc") {
		t.Fatalf("summary omits channel: %q", got)
	}
}

// Run the real build-all recipe into a temporary directory. Replace only the
// expensive verification/compiler calls and the GitHub API; the tag remote is
// a bare repository inside the fixture.
func (f *releaseFixture) setupBuild(version string) {
	f.t.Helper()
	makePath, err := exec.LookPath("make")
	if err != nil {
		f.t.Skip("release build requires make")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		f.t.Skip("release build requires sha256sum")
	}
	for _, file := range []string{"Makefile", "internal/update/targets.txt"} {
		data, err := os.ReadFile(filepath.Join("..", file))
		if err != nil {
			f.t.Fatal(err)
		}
		f.write(file, string(data), 0o644)
	}
	f.git("init", "--bare", "--quiet", "remote.git")
	f.git("remote", "add", "origin", filepath.Join(f.dir, "remote.git"))
	f.write("tools/make", `#!/bin/sh
set -eu
case "$1" in
  verify|test-race) test "$1" != "${FAIL_STAGE:-}";;
  *) exec "$REAL_MAKE" "$@" BIN_DIR=bin GO=./tools/compiler;;
esac
`, 0o755)
	f.write("tools/compiler", `#!/bin/sh
set -eu
while [ "$1" != "-o" ]; do
  if [ "$1" = "-ldflags" ]; then shift; version=${1##*=}; fi
  shift
done
out=$2
if [ "${FAIL_STAGE:-}" = version ]; then version=wrong; fi
printf '#!/bin/sh\n# %s/%s\necho "rdtui %s"\n' "$GOOS" "$GOARCH" "$version" > "$out"
chmod +x "$out"
`, 0o755)
	f.env = []string{"PATH=" + filepath.Join(f.dir, "tools") + ":" + os.Getenv("PATH"),
		"FIXTURE=" + f.dir, "REAL_MAKE=" + makePath, "NEW_VERSION=" + version,
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=tag.gpgSign", "GIT_CONFIG_VALUE_0=false"}
}

func (f *releaseFixture) verifiedAssets() []string {
	f.t.Helper()
	checksums, err := update.ParseChecksums([]byte(f.read("bin/checksums.txt")))
	if err != nil {
		f.t.Fatal(err)
	}
	assets := []string{"bin/checksums.txt"}
	for line := range strings.Lines(f.read("internal/update/targets.txt")) {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			f.t.Fatalf("invalid target: %q", line)
		}
		platform := update.Platform{OS: fields[0], Arch: fields[1]}
		name, err := platform.AssetName()
		if err != nil {
			f.t.Fatal(err)
		}
		path := "bin/" + name
		binary := f.read(path)
		if !strings.Contains(binary, "# "+platform.OS+"/"+platform.Arch+"\n") {
			f.t.Fatalf("%s was not built for %+v", name, platform)
		}
		if err := update.VerifySHA256([]byte(binary), checksums[name]); err != nil {
			f.t.Fatalf("checksum for %s: %v", name, err)
		}
		assets = append(assets, path)
	}
	return assets
}

func TestReleaseBuildTargetManifestLineEndings(t *testing.T) {
	f := newReleaseFixture(t)
	f.setupBuild("v1.3.0")
	const targetManifest = "internal/update/targets.txt"
	manifest := strings.ReplaceAll(f.read(targetManifest), "\r\n", "\n")
	manifest = strings.ReplaceAll(strings.TrimSuffix(manifest, "\n"), "\n", "\r\n")
	f.write(targetManifest, manifest, 0o644)
	if out, err := f.command("bash", "scripts/release-build.sh").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	f.verifiedAssets()
}

func TestReleasePublication(t *testing.T) {
	for _, tt := range []struct {
		name            string
		channel         string
		version         string
		priorTag        string
		newerStable     string
		publishedStable string
		action          string
		want            []string
	}{
		{"rc", "rc", "v1.3.0-rc.10", "", "", "", "create", []string{"--prerelease", "--latest=false"}},
		{"stable", "stable", "v1.3.0", "", "", "v1.2.0", "create", []string{"--latest"}},
		{"initial stable", "stable", "v1.3.0", "", "", "", "create", []string{"--latest"}},
		{"retry existing release", "rc", "v1.3.0-rc.10", "both", "", "", "upload", nil},
		{"retry fresh checkout", "stable", "v1.3.0", "remote", "", "", "create", []string{"--latest"}},
		{"retry unpushed tag", "stable", "v1.3.0", "local", "", "", "create", []string{"--latest"}},
		{"retry after newer stable published", "stable", "v1.9.0", "remote", "v1.10.0", "v1.10.0\nv1.8.0", "create", []string{"--latest=false"}},
		{"retry after newer stable tag only", "stable", "v1.9.0", "remote", "v1.10.0", "v1.8.0", "create", []string{"--latest"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.setupBuild(tt.version)
			f.write("tools/gh", `#!/bin/sh
set -eu
case "$1 $2" in
  'api repos/{owner}/{repo}/releases'|'api repos/{owner}/{repo}/releases?'*)
    [ "$CHANNEL" = stable ]
    if [ -n "$PUBLISHED_STABLE" ]; then printf '%s\n' "$PUBLISHED_STABLE"; fi
    ;;
  'release view')
    [ "$3" = "$NEW_VERSION" ] && [ "$GH_ACTION" = upload ]
    ;;
  'release create'|'release upload')
    [ "$2" != create ] || [ "${FAIL_CREATE:-}" != 1 ]
    printf '%s\0' "$@" > "$FIXTURE/gh-args"
    ;;
  *)
    printf 'unexpected gh command: %s\n' "$*" >&2
    exit 1
    ;;
esac
`, 0o755)
			f.env = append(f.env, "CHANNEL="+tt.channel, "GH_ACTION="+tt.action, "PUBLISHED_STABLE="+tt.publishedStable)
			if out, err := f.command("bash", "scripts/release-build.sh").CombinedOutput(); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			const publish = "scripts/release-publish.sh"
			ref := "refs/tags/" + tt.version
			var originalTag string
			switch tt.priorTag {
			case "both", "remote":
				first := f.command("bash", publish)
				first.Env = append(first.Env, "GH_ACTION=create", "FAIL_CREATE=1", "PUBLISHED_STABLE=")
				if out, err := first.CombinedOutput(); err == nil {
					t.Fatalf("expected first publication to fail after push: %s", out)
				}
				originalTag = f.git("--git-dir", "remote.git", "rev-parse", "--verify", ref)
				if tt.priorTag == "remote" {
					f.git("tag", "-d", tt.version)
				}
			case "local":
				f.git("-c", "user.name=Release Test", "-c", "user.email=test@example.com", "tag", "-a", tt.version, "-m", "previous attempt")
				originalTag = f.git("rev-parse", ref)
			}
			wantTags := []string{tt.version}
			if tt.newerStable != "" {
				f.git("tag", tt.newerStable)
				f.git("push", "origin", "refs/tags/"+tt.newerStable)
				wantTags = append(wantTags, tt.newerStable)
				slices.Sort(wantTags)
			}
			if out, err := f.command("bash", publish).CombinedOutput(); err != nil {
				t.Fatalf("publish: %v\n%s", err, out)
			}
			if originalTag != "" && f.git("--git-dir", "remote.git", "rev-parse", ref) != originalTag {
				t.Fatal("retry replaced the original tag object")
			}
			if got := f.git("--git-dir", "remote.git", "tag", "--list", "--sort=refname"); got != strings.Join(wantTags, "\n") {
				t.Fatalf("remote tags = %q, want %q", got, wantTags)
			}
			got := strings.Split(strings.TrimSuffix(f.read("gh-args"), "\x00"), "\x00")
			want := f.verifiedAssets()
			if tt.action == "upload" {
				want = append(want, "--clobber")
			} else {
				want = append(want, "--verify-tag", "--title="+tt.version, "--notes=Release "+tt.version)
				want = append(want, tt.want...)
			}
			if len(got) < 3 || !slices.Equal(got[:3], []string{"release", tt.action, tt.version}) {
				t.Fatalf("wrong gh command: %q", got)
			}
			// Preserve flag/value pairing, but allow independent flags and assets
			// to appear in any order.
			var options []string
			for i := 3; i < len(got); i++ {
				arg := got[i]
				if (arg == "--title" || arg == "--notes") && i+1 < len(got) {
					i++
					arg += "=" + got[i]
				}
				options = append(options, arg)
			}
			slices.Sort(options)
			slices.Sort(want)
			if !slices.Equal(options, want) {
				t.Fatalf("gh options/assets = %q, want %q", options, want)
			}
		})
	}
}

func TestReleaseRejectsConflictingTag(t *testing.T) {
	const version = "v1.3.0"
	const ref = "refs/tags/" + version
	for _, conflict := range []string{"local", "remote"} {
		t.Run(conflict, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.setupBuild(version)
			f.env = append(f.env, "CHANNEL=stable")
			f.write("tools/gh", "#!/bin/sh\necho called >> \"$FIXTURE/gh-log\"\n", 0o755)
			old := f.git("rev-parse", "HEAD")
			f.git("-c", "user.name=Release Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "release candidate")
			local, remote := f.git("rev-parse", "HEAD"), old
			if conflict == "local" {
				local, remote = remote, local
			}
			f.git("tag", version, local)
			f.git("push", "origin", remote+":"+ref)
			out, err := f.command("bash", "scripts/release-publish.sh").CombinedOutput()
			if err == nil || !strings.Contains(string(out), conflict+" tag "+version) {
				t.Fatalf("expected %s tag conflict: %v\n%s", conflict, err, out)
			}
			if f.git("rev-parse", ref) != local || f.git("--git-dir", "remote.git", "rev-parse", ref) != remote {
				t.Fatal("conflicting tags changed")
			}
			if _, err := os.Stat(filepath.Join(f.dir, "gh-log")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("release API called after tag conflict: %v", err)
			}
		})
	}
}

func TestReleaseFailureDoesNotPushTag(t *testing.T) {
	for _, stage := range []string{"verify", "test-race", "version", "checksums"} {
		t.Run(stage, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.setupBuild("v1.3.0-rc.10")
			f.env = append(f.env, "FAIL_STAGE="+stage)
			if stage == "checksums" {
				f.write("tools/sha256sum", "#!/bin/sh\nexit 1\n", 0o755)
			}
			out, err := f.command("bash", "scripts/release-build.sh").CombinedOutput()
			if err == nil {
				t.Fatalf("expected failed workflow: %s", out)
			}
			if tags := f.git("--git-dir", "remote.git", "tag", "--list"); tags != "" {
				t.Fatalf("failed workflow pushed tags: %s", tags)
			}
		})
	}
}
