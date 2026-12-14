package version_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/cory/actrls/internal/protocol"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to resolve caller file path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func runCmd(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("command %s %v failed: %v\noutput:\n%s", name, args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestNextSemVerScript(t *testing.T) {
	script := filepath.Join(repoRoot(t), "scripts", "next-semver.sh")
	repo := t.TempDir()

	runCmd(t, repo, "git", "init", "-b", "main")
	runCmd(t, repo, "git", "config", "user.name", "Test Bot")
	runCmd(t, repo, "git", "config", "user.email", "test@example.com")
	runCmd(t, repo, "git", "config", "commit.gpgsign", "false")
	runCmd(t, repo, "git", "config", "tag.gpgsign", "false")

	commitFile := func(filename, content, msg string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, filename), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", filename, err)
		}
		runCmd(t, repo, "git", "add", filename)
		runCmd(t, repo, "git", "commit", "-m", msg)
	}

	// 1. No prior tags -> initial v0.1.0
	commitFile("a.txt", "1\n", "chore: initial commit")
	if got := runCmd(t, repo, script, "--repo-dir", repo); got != "v0.1.0" {
		t.Fatalf("no prior tags: got %q, want %q", got, "v0.1.0")
	}

	// 2. HEAD already tagged with v0.1.0 -> ALREADY_TAGGED=v0.1.0
	runCmd(t, repo, "git", "tag", "v0.1.0")
	if got := runCmd(t, repo, script, "--repo-dir", repo); got != "ALREADY_TAGGED=v0.1.0" {
		t.Fatalf("already tagged HEAD: got %q, want %q", got, "ALREADY_TAGGED=v0.1.0")
	}

	// 3. Patch bump on fix:
	commitFile("b.txt", "2\n", "fix(hub): handle edge case")
	if got := runCmd(t, repo, script, "--repo-dir", repo); got != "v0.1.1" {
		t.Fatalf("patch bump: got %q, want %q", got, "v0.1.1")
	}
	runCmd(t, repo, "git", "tag", "v0.1.1")

	// 4. Minor bump on feat(scope):
	commitFile("c.txt", "3\n", "feat(web): add dual-track updates panel")
	if got := runCmd(t, repo, script, "--repo-dir", repo); got != "v0.2.0" {
		t.Fatalf("minor bump (feat(scope):): got %q, want %q", got, "v0.2.0")
	}
	runCmd(t, repo, "git", "tag", "v0.2.0")

	// 5. Minor bump on feat!: with non-semver tags present on HEAD
	commitFile("d.txt", "4\n", "fix: minor tweak")
	commitFile("e.txt", "5\n", "feat!: breaking protocol change")
	runCmd(t, repo, "git", "tag", "dev-latest")
	runCmd(t, repo, "git", "tag", "v0.2.1-rc1")
	if got := runCmd(t, repo, script, "--repo-dir", repo); got != "v0.3.0" {
		t.Fatalf("minor bump (feat!: with non-semver tags): got %q, want %q", got, "v0.3.0")
	}
}

func TestReleaseScriptsSyntaxAndHelp(t *testing.T) {
	root := repoRoot(t)
	scripts := []string{
		filepath.Join(root, "scripts", "next-semver.sh"),
		filepath.Join(root, "scripts", "build-release.sh"),
		filepath.Join(root, "scripts", "install-hub-service.sh"),
	}

	for _, script := range scripts {
		t.Run(filepath.Base(script), func(t *testing.T) {
			info, err := os.Stat(script)
			if err != nil {
				t.Fatalf("stat %s: %v", script, err)
			}
			if info.Mode()&0o111 == 0 {
				t.Fatalf("%s is not executable (mode=%v)", script, info.Mode())
			}

			runCmd(t, root, "bash", "-n", script)
			helpOut := runCmd(t, root, script, "--help")
			if !strings.Contains(helpOut, "Usage:") {
				t.Fatalf("%s --help output missing 'Usage:':\n%s", script, helpOut)
			}
		})
	}
}

func fileSHA256(t *testing.T, path string) (string, int64) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		t.Fatalf("hash %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), n
}

func readTarEntries(t *testing.T, path string) map[string][]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open tarball %s: %v", path, err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader %s: %v", path, err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	entries := make(map[string][]byte)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read tar %s: %v", path, err)
		}
		if hdr.Typeflag != tar.TypeReg {
			t.Fatalf("tar %s contains non-regular entry %q (type=%d)", path, hdr.Name, hdr.Typeflag)
		}
		if strings.Contains(hdr.Name, "/") || strings.Contains(hdr.Name, "..") || strings.HasPrefix(hdr.Name, "._") {
			t.Fatalf("tar %s contains unsafe or non-top-level entry %q", path, hdr.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read entry %q from %s: %v", hdr.Name, path, err)
		}
		entries[hdr.Name] = data
	}
	return entries
}

func TestBuildReleaseScriptSmoke(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "build-release.sh")
	outDir := t.TempDir()
	platform := fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH)

	runCmd(t, root, script,
		"--channel", "dev",
		"--version", "dev-test",
		"--tag", "dev-latest",
		"--platforms", platform,
		"--out", outDir,
		"--skip-web-build",
	)

	manifestBytes, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}

	var manifest protocol.UpdateManifest
	dec := json.NewDecoder(bytes.NewReader(manifestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&manifest); err != nil {
		t.Fatalf("decode manifest.json into protocol.UpdateManifest: %v\njson:\n%s", err, string(manifestBytes))
	}

	if manifest.SchemaVersion != 1 {
		t.Fatalf("SchemaVersion = %d, want 1", manifest.SchemaVersion)
	}
	if manifest.Channel != "dev" {
		t.Fatalf("Channel = %q, want dev", manifest.Channel)
	}
	if manifest.Version != "dev-test" {
		t.Fatalf("Version = %q, want dev-test", manifest.Version)
	}
	if manifest.Tag != "dev-latest" {
		t.Fatalf("Tag = %q, want dev-latest", manifest.Tag)
	}
	if len(manifest.Commit) != 40 {
		t.Fatalf("Commit = %q (len=%d), want 40-char SHA", manifest.Commit, len(manifest.Commit))
	}
	if manifest.ShortCommit != manifest.Commit[:7] {
		t.Fatalf("ShortCommit = %q, want %q", manifest.ShortCommit, manifest.Commit[:7])
	}
	if _, err := time.Parse(time.RFC3339, manifest.BuiltAt); err != nil {
		t.Fatalf("BuiltAt %q is not valid RFC3339: %v", manifest.BuiltAt, err)
	}
	wantReleaseURL := "https://github.com/66Ronghua99/ACtrls/releases/tag/dev-latest"
	if manifest.ReleaseURL != wantReleaseURL {
		t.Fatalf("ReleaseURL = %q, want %q", manifest.ReleaseURL, wantReleaseURL)
	}
	if strings.TrimSpace(manifest.Notes) == "" {
		t.Fatal("manifest.Notes is empty")
	}

	hubKey := fmt.Sprintf("hub-%s-%s", runtime.GOOS, runtime.GOARCH)
	agentKey := fmt.Sprintf("agent-%s-%s", runtime.GOOS, runtime.GOARCH)
	if len(manifest.Artifacts) != 2 {
		t.Fatalf("expected 2 artifacts, got %d (%v)", len(manifest.Artifacts), manifest.Artifacts)
	}

	// Parse checksums.txt and compare against both disk SHA-256 and manifest.json.
	checksumData, err := os.ReadFile(filepath.Join(outDir, "checksums.txt"))
	if err != nil {
		t.Fatalf("read checksums.txt: %v", err)
	}
	checksums := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(checksumData)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("malformed checksums.txt line: %q", line)
		}
		checksums[fields[1]] = fields[0]
	}

	checkArtifact := func(key, wantFilename string, wantEntries []string) map[string][]byte {
		t.Helper()
		art, ok := manifest.Artifacts[key]
		if !ok {
			t.Fatalf("missing artifact key %q in manifest", key)
		}
		if art.Filename != wantFilename {
			t.Fatalf("artifact %q filename = %q, want %q", key, art.Filename, wantFilename)
		}
		wantURL := "https://github.com/66Ronghua99/ACtrls/releases/download/dev-latest/" + wantFilename
		if art.URL != wantURL {
			t.Fatalf("artifact %q URL = %q, want %q", key, art.URL, wantURL)
		}

		tarPath := filepath.Join(outDir, wantFilename)
		gotSHA, gotSize := fileSHA256(t, tarPath)
		if art.SHA256 != gotSHA {
			t.Fatalf("artifact %q sha256 = %q, disk = %q", key, art.SHA256, gotSHA)
		}
		if art.Size != gotSize {
			t.Fatalf("artifact %q size = %d, disk = %d", key, art.Size, gotSize)
		}
		if checksums[wantFilename] != gotSHA {
			t.Fatalf("checksums.txt[%q] = %q, want %q", wantFilename, checksums[wantFilename], gotSHA)
		}

		entries := readTarEntries(t, tarPath)
		gotNames := make([]string, 0, len(entries))
		for name := range entries {
			gotNames = append(gotNames, name)
		}
		sort.Strings(gotNames)
		sort.Strings(wantEntries)
		if strings.Join(gotNames, ",") != strings.Join(wantEntries, ",") {
			t.Fatalf("tar %s entries = %v, want %v", wantFilename, gotNames, wantEntries)
		}
		return entries
	}

	hubEntries := checkArtifact(hubKey, fmt.Sprintf("actrls-hub-%s-%s.tar.gz", runtime.GOOS, runtime.GOARCH), []string{"hub"})
	checkArtifact(agentKey, fmt.Sprintf("actrls-agent-%s-%s.tar.gz", runtime.GOOS, runtime.GOARCH), []string{"actrl", "agent-server"})

	// Verify ldflags metadata actually made it into the compiled hub binary.
	extractedHub := filepath.Join(outDir, "hub-extracted")
	if err := os.WriteFile(extractedHub, hubEntries["hub"], 0o755); err != nil {
		t.Fatalf("write extracted hub: %v", err)
	}
	verOut := runCmd(t, outDir, extractedHub, "version")
	for _, want := range []string{"dev-test", "channel=dev", "commit=" + manifest.ShortCommit} {
		if !strings.Contains(verOut, want) {
			t.Fatalf("built hub version output %q missing %q", verOut, want)
		}
	}
}

type workflowFile struct {
	Name        string            `yaml:"name"`
	On          any               `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Concurrency map[string]any    `yaml:"concurrency"`
	Jobs        map[string]struct {
		Needs       any               `yaml:"needs"`
		If          string            `yaml:"if"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []struct {
			Name string `yaml:"name"`
			Uses string `yaml:"uses"`
			Run  string `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func TestGitHubWorkflowsYAMLAndGuards(t *testing.T) {
	root := repoRoot(t)
	workflowsDir := filepath.Join(root, ".github", "workflows")

	parseWorkflow := func(filename string) workflowFile {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(workflowsDir, filename))
		if err != nil {
			t.Fatalf("read %s: %v", filename, err)
		}
		var wf workflowFile
		if err := yaml.Unmarshal(raw, &wf); err != nil {
			t.Fatalf("parse %s as YAML: %v", filename, err)
		}
		if wf.On == nil {
			t.Fatalf("%s missing 'on' triggers", filename)
		}
		if len(wf.Jobs) == 0 {
			t.Fatalf("%s has no jobs", filename)
		}
		return wf
	}

	assertHasTestGate := func(filename string, wf workflowFile) {
		t.Helper()
		testJob, ok := wf.Jobs["test"]
		if !ok {
			t.Fatalf("%s missing 'test' job", filename)
		}
		if testJob.Permissions["contents"] != "read" || len(testJob.Permissions) != 1 {
			t.Fatalf("%s test job permissions = %v, want {contents: read}", filename, testJob.Permissions)
		}
		var combinedRun strings.Builder
		for _, step := range testJob.Steps {
			combinedRun.WriteString(step.Run)
			combinedRun.WriteByte('\n')
		}
		scriptText := combinedRun.String()
		required := []string{
			"go vet ./...",
			"go test -race ./...",
			"pnpm --dir packages/protocol-ts test",
			"pnpm --dir web test",
			"pnpm --dir web build",
		}
		for _, cmd := range required {
			if !strings.Contains(scriptText, cmd) {
				t.Fatalf("%s test job missing required command %q", filename, cmd)
			}
		}
		if strings.Index(scriptText, "pnpm --dir web build") > strings.Index(scriptText, "go test -race ./...") {
			t.Fatalf("%s test job must run 'pnpm --dir web build' before 'go test -race ./...' so embedded webui assets exist", filename)
		}
	}

	assertNeedsTest := func(filename, jobName string, needs any) {
		t.Helper()
		switch v := needs.(type) {
		case string:
			if v == "test" {
				return
			}
		case []any:
			for _, item := range v {
				if s, ok := item.(string); ok && s == "test" {
					return
				}
			}
		}
		t.Fatalf("%s job %q must depend on 'test' (got needs=%v)", filename, jobName, needs)
	}

	// 1. ci.yml
	ci := parseWorkflow("ci.yml")
	if ci.Permissions["contents"] != "read" {
		t.Fatalf("ci.yml top-level permissions = %v, want contents: read", ci.Permissions)
	}
	assertHasTestGate("ci.yml", ci)

	// 2. dev-build.yml
	dev := parseWorkflow("dev-build.yml")
	assertHasTestGate("dev-build.yml", dev)
	pubDev, ok := dev.Jobs["publish-dev"]
	if !ok {
		t.Fatal("dev-build.yml missing 'publish-dev' job")
	}
	assertNeedsTest("dev-build.yml", "publish-dev", pubDev.Needs)
	if !strings.Contains(pubDev.If, "github.repository == '66Ronghua99/ACtrls'") {
		t.Fatalf("dev-build.yml publish-dev missing canonical repo guard, got if=%q", pubDev.If)
	}
	if pubDev.Permissions["contents"] != "write" || len(pubDev.Permissions) != 1 {
		t.Fatalf("dev-build.yml publish-dev permissions = %v, want {contents: write}", pubDev.Permissions)
	}

	// 3. release.yml
	rel := parseWorkflow("release.yml")
	assertHasTestGate("release.yml", rel)
	pubRel, ok := rel.Jobs["publish-release"]
	if !ok {
		t.Fatal("release.yml missing 'publish-release' job")
	}
	assertNeedsTest("release.yml", "publish-release", pubRel.Needs)
	if !strings.Contains(pubRel.If, "github.repository == '66Ronghua99/ACtrls'") {
		t.Fatalf("release.yml publish-release missing canonical repo guard, got if=%q", pubRel.If)
	}
	if pubRel.Permissions["contents"] != "write" || len(pubRel.Permissions) != 1 {
		t.Fatalf("release.yml publish-release permissions = %v, want {contents: write}", pubRel.Permissions)
	}
}
