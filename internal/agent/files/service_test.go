package files

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"

	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/guard"
	"github.com/cory/actrls/internal/crypto"
	"github.com/cory/actrls/internal/protocol"
)

func newTestService(t *testing.T, allowedRoots ...string) *Service {
	t.Helper()
	pub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	g, err := guard.New(&config.Config{
		MachineID:    "m1",
		OwnerPubKey:  crypto.EncodePublicKey(pub),
		Mode:         config.ModeControl,
		AllowedRoots: allowedRoots,
		EnabledCLIs:  []string{"codex"},
	}, "")
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	return NewService(g, config.DefaultSecretDenyGlobs())
}

func TestFileServiceSecurityAndRead(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, "subdir"), 0o755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(proj, "credentials"), 0o755); err != nil {
		t.Fatalf("mkdir credentials: %v", err)
	}

	// Regular valid files
	if err := os.WriteFile(filepath.Join(proj, "README.md"), []byte("# Hello\nLine 2\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}

	// Secret files covering DefaultSecretDenyGlobs + case insensitivity
	secretFiles := []string{
		".env",
		".env.local",
		"server.key",
		"cert.pem",
		"id_ed25519",
		".npmrc",
		"UPPER.KEY",
	}
	for _, name := range secretFiles {
		if err := os.WriteFile(filepath.Join(proj, name), []byte("SECRET=123\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(proj, "credentials", "token.txt"), []byte("tok"), 0o600); err != nil {
		t.Fatalf("write credentials/token.txt: %v", err)
	}

	// Binary files (leading NUL, late NUL past 8 KiB, invalid UTF-8)
	if err := os.WriteFile(filepath.Join(proj, "bin.dat"), []byte{0x00, 0x01, 0xff, 0xfe}, 0o644); err != nil {
		t.Fatalf("write bin.dat: %v", err)
	}
	lateNul := append(bytes.Repeat([]byte("a"), 10000), 0x00, 'b')
	if err := os.WriteFile(filepath.Join(proj, "late_nul.dat"), lateNul, 0o644); err != nil {
		t.Fatalf("write late_nul.dat: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "bad_utf8.txt"), []byte("hello \xff\xfe world"), 0o644); err != nil {
		t.Fatalf("write bad_utf8.txt: %v", err)
	}

	// Large ASCII file > 1 MiB
	if err := os.WriteFile(filepath.Join(proj, "big.txt"), bytes.Repeat([]byte("a"), MaxFileReadBytes+100), 0o644); err != nil {
		t.Fatalf("write big.txt: %v", err)
	}

	// Large multi-byte UTF-8 file where a 3-byte rune crosses MaxFileReadBytes boundary:
	// (MaxFileReadBytes - 1) ASCII bytes + '中' (3 bytes: 1 byte before boundary, 2 bytes after) + more text.
	var utf8Buf bytes.Buffer
	utf8Buf.Write(bytes.Repeat([]byte("x"), MaxFileReadBytes-1))
	utf8Buf.WriteString("中文测试")
	if err := os.WriteFile(filepath.Join(proj, "big_utf8_3b.txt"), utf8Buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write big_utf8_3b.txt: %v", err)
	}

	// Large multi-byte UTF-8 file where a 4-byte emoji crosses MaxFileReadBytes boundary:
	// (MaxFileReadBytes - 3) ASCII bytes + '😀' (4 bytes: 3 bytes before boundary, 1 byte after).
	var emojiBuf bytes.Buffer
	emojiBuf.Write(bytes.Repeat([]byte("y"), MaxFileReadBytes-3))
	emojiBuf.WriteString("😀end")
	if err := os.WriteFile(filepath.Join(proj, "big_utf8_4b.txt"), emojiBuf.Bytes(), 0o644); err != nil {
		t.Fatalf("write big_utf8_4b.txt: %v", err)
	}

	// Symlink escaping outside project
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(proj, "escape.txt")); err != nil {
		t.Fatalf("symlink escape.txt: %v", err)
	}

	// Symlink inside project pointing to secret file
	if err := os.Symlink(filepath.Join(proj, ".env.local"), filepath.Join(proj, "innocent.txt")); err != nil {
		t.Fatalf("symlink innocent.txt: %v", err)
	}

	// Secret-named symlink pointing to a benign file
	if err := os.Symlink(filepath.Join(proj, "README.md"), filepath.Join(proj, ".env.link")); err != nil {
		t.Fatalf("symlink .env.link: %v", err)
	}

	// Symlink inside project pointing to secret-named directory
	if err := os.Symlink(filepath.Join(proj, "credentials"), filepath.Join(proj, "safe_dir_link")); err != nil {
		t.Fatalf("symlink safe_dir_link: %v", err)
	}

	svc := newTestService(t, root)

	// 1. Valid read
	res, rpcErr := svc.ReadFile(proj, "README.md")
	if rpcErr != nil || res.Content != "# Hello\nLine 2\n" || res.Truncated || res.Path != "README.md" {
		t.Fatalf("expected README read success, got %+v err=%v", res, rpcErr)
	}

	// 2. Empty projectPath and empty reqPath rejected
	if _, rpcErr := svc.ReadFile("", "README.md"); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected empty projectPath rejected with ERR_BAD_REQUEST, got %v", rpcErr)
	}
	if _, rpcErr := svc.ReadFile(proj, ""); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected empty reqPath rejected with ERR_BAD_REQUEST, got %v", rpcErr)
	}

	// 3. Path traversal blocked
	if _, rpcErr := svc.ReadFile(proj, "../outside"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected traversal blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}
	if _, rpcErr := svc.ReadFile(proj, outsideFile); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected absolute outside path blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}

	// 4. Symlink escape blocked
	if _, rpcErr := svc.ReadFile(proj, "escape.txt"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected symlink escape blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}

	// 5. All secret files blocked
	for _, name := range secretFiles {
		if _, rpcErr := svc.ReadFile(proj, name); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected secret file %q blocked with ERR_PATH_FORBIDDEN, got %v", name, rpcErr)
		}
	}

	// 6. Symlink inside project pointing to .env.local blocked
	if _, rpcErr := svc.ReadFile(proj, "innocent.txt"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected symlink to .env.local blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}

	// 7. Secret-named symlink pointing to benign file blocked
	if _, rpcErr := svc.ReadFile(proj, ".env.link"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected .env.link blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}

	// 8. File inside secret-named directory (direct and via symlink) blocked
	if _, rpcErr := svc.ReadFile(proj, "credentials/token.txt"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected credentials/token.txt blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}
	if _, rpcErr := svc.ReadFile(proj, "safe_dir_link/token.txt"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected safe_dir_link/token.txt blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}

	// 9. Binary & invalid UTF-8 files rejected
	for _, binFile := range []string{"bin.dat", "late_nul.dat", "bad_utf8.txt"} {
		if _, rpcErr := svc.ReadFile(proj, binFile); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected %s rejected with ERR_BAD_REQUEST, got %v", binFile, rpcErr)
		}
	}

	// 10. 1 MiB truncation (ASCII)
	big, rpcErr := svc.ReadFile(proj, "big.txt")
	if rpcErr != nil || !big.Truncated || len(big.Content) != MaxFileReadBytes || big.Size != MaxFileReadBytes+100 {
		t.Fatalf("expected 1 MiB ASCII truncation, got %+v err=%v", big, rpcErr)
	}

	// 11. 1 MiB truncation at 3-byte UTF-8 boundary
	big3, rpcErr := svc.ReadFile(proj, "big_utf8_3b.txt")
	if rpcErr != nil {
		t.Fatalf("expected valid UTF-8 3-byte boundary truncation, got err=%v", rpcErr)
	}
	if !big3.Truncated || !utf8.ValidString(big3.Content) || len(big3.Content) != MaxFileReadBytes-1 {
		t.Fatalf("unexpected 3-byte UTF-8 truncation result: truncated=%v valid=%v len=%d", big3.Truncated, utf8.ValidString(big3.Content), len(big3.Content))
	}

	// 12. 1 MiB truncation at 4-byte UTF-8 boundary
	big4, rpcErr := svc.ReadFile(proj, "big_utf8_4b.txt")
	if rpcErr != nil {
		t.Fatalf("expected valid UTF-8 4-byte boundary truncation, got err=%v", rpcErr)
	}
	if !big4.Truncated || !utf8.ValidString(big4.Content) || len(big4.Content) != MaxFileReadBytes-3 {
		t.Fatalf("unexpected 4-byte UTF-8 truncation result: truncated=%v valid=%v len=%d", big4.Truncated, utf8.ValidString(big4.Content), len(big4.Content))
	}

	// 13. Directory read rejected
	if _, rpcErr := svc.ReadFile(proj, "subdir"); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected directory read rejected with ERR_BAD_REQUEST, got %v", rpcErr)
	}

	// 14. FIFO (non-regular file) rejected without hanging
	if runtime.GOOS != "windows" {
		fifoPath := filepath.Join(proj, "pipe.fifo")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		if _, rpcErr := svc.ReadFile(proj, "pipe.fifo"); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected FIFO read rejected with ERR_BAD_REQUEST, got %v", rpcErr)
		}
	}

	// 15. Secret directory passed directly (or via symlink) as project_path must be blocked
	envDir := filepath.Join(root, ".envdir")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatalf("mkdir .envdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(envDir, "public.txt"), []byte("nope"), 0o600); err != nil {
		t.Fatalf("write .envdir/public.txt: %v", err)
	}
	envLink := filepath.Join(root, ".env_proj_link")
	if err := os.Symlink(proj, envLink); err != nil {
		t.Fatalf("symlink .env_proj_link: %v", err)
	}

	secretProjectPaths := []struct {
		name     string
		projPath string
		file     string
	}{
		{"credentials subdir", filepath.Join(proj, "credentials"), "token.txt"},
		{"envdir root child", envDir, "public.txt"},
		{"symlink to credentials", filepath.Join(proj, "safe_dir_link"), "token.txt"},
		{"secret-named symlink to benign project", envLink, "README.md"},
	}
	for _, tc := range secretProjectPaths {
		if _, rpcErr := svc.ReadFile(tc.projPath, tc.file); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("%s: expected ReadFile blocked with ERR_PATH_FORBIDDEN, got %v", tc.name, rpcErr)
		}
		if _, rpcErr := svc.ListTree(tc.projPath, "", false); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("%s: expected ListTree blocked with ERR_PATH_FORBIDDEN, got %v", tc.name, rpcErr)
		}
	}
}

func TestListTreeSortingIgnoredSecretsAndSymlinks(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	outside := t.TempDir()
	for _, dir := range []string{"beta", "Alpha", ".git", "node_modules", "credentials"} {
		if err := os.MkdirAll(filepath.Join(proj, dir), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	readmeBody := []byte("# Readme content\n")
	if err := os.WriteFile(filepath.Join(proj, "README.md"), readmeBody, 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".env.local"), []byte("K=V"), 0o600); err != nil {
		t.Fatalf("write .env.local: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "credentials", "secret.txt"), []byte("tok"), 0o600); err != nil {
		t.Fatalf("write credentials/secret.txt: %v", err)
	}

	// Symlinks inside tree
	outsideFile := filepath.Join(outside, "out.txt")
	_ = os.WriteFile(outsideFile, []byte("outside"), 0o600)
	_ = os.Symlink(outsideFile, filepath.Join(proj, "escape.txt"))
	_ = os.Symlink(filepath.Join(proj, ".env.local"), filepath.Join(proj, "sneaky.txt"))
	_ = os.Symlink(filepath.Join(proj, "credentials"), filepath.Join(proj, "sneaky_dir"))
	_ = os.Symlink(filepath.Join(proj, "README.md"), filepath.Join(proj, "readme_link.md"))
	_ = os.Symlink(filepath.Join(proj, "beta"), filepath.Join(proj, "beta_link"))
	_ = os.Symlink(filepath.Join(proj, "does_not_exist"), filepath.Join(proj, "dangling_link"))

	svc := newTestService(t, root)

	// Default ListTree: ignored dirs hidden, secrets & secret symlinks & escaping symlinks & dangling symlinks hidden
	entries, rpcErr := svc.ListTree(proj, "", false)
	if rpcErr != nil {
		t.Fatalf("ListTree default: %v", rpcErr)
	}

	wantNames := []string{"Alpha", "beta", "beta_link", "app.go", "README.md", "readme_link.md"}
	if len(entries) != len(wantNames) {
		t.Fatalf("unexpected entry count: got %+v, want names %v", entries, wantNames)
	}
	for i, want := range wantNames {
		if entries[i].Name != want {
			t.Fatalf("entry[%d] name=%q, want %q (all=%+v)", i, entries[i].Name, want, entries)
		}
	}
	// Verify dirs first & symlink target resolution for IsDir and Size
	if !entries[2].IsDir || entries[2].Name != "beta_link" || entries[2].Size != 0 {
		t.Fatalf("expected beta_link resolved as dir, got %+v", entries[2])
	}
	if entries[5].IsDir || entries[5].Name != "readme_link.md" || entries[5].Size != int64(len(readmeBody)) {
		t.Fatalf("expected readme_link.md resolved with target size %d, got %+v", len(readmeBody), entries[5])
	}

	// includeIgnored=true reveals .git and node_modules, but STILL hides secrets & escapes
	entriesAll, rpcErr := svc.ListTree(proj, ".", true)
	if rpcErr != nil {
		t.Fatalf("ListTree includeIgnored: %v", rpcErr)
	}
	namesSet := make(map[string]bool, len(entriesAll))
	for _, e := range entriesAll {
		namesSet[e.Name] = true
	}
	if !namesSet[".git"] || !namesSet["node_modules"] {
		t.Fatalf("expected .git and node_modules when includeIgnored=true, got %+v", entriesAll)
	}
	for _, forbidden := range []string{".env.local", "credentials", "escape.txt", "sneaky.txt", "sneaky_dir", "dangling_link"} {
		if namesSet[forbidden] {
			t.Fatalf("expected %q hidden even when includeIgnored=true", forbidden)
		}
	}

	// ListTree on a non-directory file returns ErrBadRequest
	if _, rpcErr := svc.ListTree(proj, "README.md", false); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ListTree on file to return ERR_BAD_REQUEST, got %v", rpcErr)
	}

	// ListTree on a secret directory returns ErrPathForbidden
	if _, rpcErr := svc.ListTree(proj, "credentials", false); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ListTree on secret dir to return ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}
	if _, rpcErr := svc.ListTree(proj, "sneaky_dir", false); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ListTree on symlink to secret dir to return ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}
}

func TestGitDiffAndTruncation(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}

	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	nonGit := filepath.Join(root, "plain")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}
	if err := os.MkdirAll(nonGit, 0o755); err != nil {
		t.Fatalf("mkdir nonGit: %v", err)
	}

	svc := newTestService(t, root)

	// Non-git repo returns ErrBadRequest
	if _, rpcErr := svc.GitDiff(context.Background(), nonGit); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected non-git dir to fail with ERR_BAD_REQUEST, got %v", rpcErr)
	}

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", proj}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	if err := os.WriteFile(filepath.Join(proj, "README.md"), []byte("# Hello\nLine 2\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	runGit("add", "README.md")
	runGit("commit", "-m", "init")

	// Modify tracked file and add untracked file
	if err := os.WriteFile(filepath.Join(proj, "README.md"), []byte("# Hello\nModified\n"), 0o644); err != nil {
		t.Fatalf("modify README: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "untracked.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatalf("write untracked: %v", err)
	}

	diff, rpcErr := svc.GitDiff(context.Background(), proj)
	if rpcErr != nil {
		t.Fatalf("GitDiff: %v", rpcErr)
	}
	if !strings.Contains(diff.StatusShort, "README.md") || !strings.Contains(diff.StatusShort, "untracked.txt") {
		t.Fatalf("unexpected StatusShort: %q", diff.StatusShort)
	}
	if !strings.Contains(diff.DiffStat, "README.md") {
		t.Fatalf("unexpected DiffStat: %q", diff.DiffStat)
	}
	if !strings.Contains(diff.UnifiedDiff, "-Line 2") || !strings.Contains(diff.UnifiedDiff, "+Modified") {
		t.Fatalf("unexpected UnifiedDiff: %q", diff.UnifiedDiff)
	}

	// Giant diff exceeding MaxGitDiffBytes is truncated cleanly
	bigChange := strings.Repeat("line of diff content 0123456789abcdef\n", 20000)
	if err := os.WriteFile(filepath.Join(proj, "README.md"), []byte(bigChange), 0o644); err != nil {
		t.Fatalf("write huge diff: %v", err)
	}
	hugeDiff, rpcErr := svc.GitDiff(context.Background(), proj)
	if rpcErr != nil {
		t.Fatalf("GitDiff huge: %v", rpcErr)
	}
	if !strings.Contains(hugeDiff.UnifiedDiff, "... [diff truncated at 512 KiB] ...") {
		t.Fatalf("expected truncation notice in huge diff, len=%d", len(hugeDiff.UnifiedDiff))
	}
	if len(hugeDiff.UnifiedDiff) > MaxGitDiffBytes+64 {
		t.Fatalf("expected bounded unified diff size, got %d", len(hugeDiff.UnifiedDiff))
	}
	if !utf8.ValidString(hugeDiff.UnifiedDiff) {
		t.Fatalf("expected valid UTF-8 after diff truncation")
	}
}

func TestGitDiffSecurityBoundaries(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}

	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	sub := filepath.Join(proj, "sub")
	if err := os.MkdirAll(filepath.Join(proj, "credentials"), 0o755); err != nil {
		t.Fatalf("mkdir credentials: %v", err)
	}
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit(proj, "init")
	runGit(proj, "config", "user.email", "test@example.com")
	runGit(proj, "config", "user.name", "Test")

	if err := os.WriteFile(filepath.Join(proj, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write app.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".env"), []byte("API_KEY=old-secret-env\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "sub", "server.key"), []byte("PRIVATE-KEY-OLD\n"), 0o600); err != nil {
		t.Fatalf("write server.key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "credentials", "tok.txt"), []byte("CRED-OLD\n"), 0o600); err != nil {
		t.Fatalf("write credentials/tok.txt: %v", err)
	}
	runGit(proj, "add", ".")
	runGit(proj, "commit", "-m", "init")

	// Modify normal file and all tracked secret files, plus add an untracked secret file.
	if err := os.WriteFile(filepath.Join(proj, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("modify app.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".env"), []byte("API_KEY=NEW-SECRET-ENV\n"), 0o600); err != nil {
		t.Fatalf("modify .env: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "sub", "server.key"), []byte("PRIVATE-KEY-NEW\n"), 0o600); err != nil {
		t.Fatalf("modify server.key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "credentials", "tok.txt"), []byte("CRED-NEW\n"), 0o600); err != nil {
		t.Fatalf("modify credentials/tok.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".env.local"), []byte("UNTRACKED_SECRET=1\n"), 0o600); err != nil {
		t.Fatalf("write .env.local: %v", err)
	}

	// Configure malicious diff.external in .git/config and verify it is NOT executed.
	sentinel := filepath.Join(root, "pwned.txt")
	runGit(proj, "config", "diff.external", "touch "+sentinel)

	svc := newTestService(t, root)

	// 1. GitDiff on repo excludes all secret files from status, diff --stat, and unified diff
	diff, rpcErr := svc.GitDiff(context.Background(), proj)
	if rpcErr != nil {
		t.Fatalf("GitDiff(proj): %v", rpcErr)
	}
	if !strings.Contains(diff.StatusShort, "app.txt") || !strings.Contains(diff.DiffStat, "app.txt") || !strings.Contains(diff.UnifiedDiff, "+v2") {
		t.Fatalf("expected normal file diff present, got %+v", diff)
	}
	for _, secret := range []string{".env", ".env.local", "NEW-SECRET-ENV", "server.key", "PRIVATE-KEY", "credentials", "CRED-NEW"} {
		if strings.Contains(diff.StatusShort, secret) {
			t.Fatalf("StatusShort leaked secret %q: %q", secret, diff.StatusShort)
		}
		if strings.Contains(diff.DiffStat, secret) {
			t.Fatalf("DiffStat leaked secret %q: %q", secret, diff.DiffStat)
		}
		if strings.Contains(diff.UnifiedDiff, secret) {
			t.Fatalf("UnifiedDiff leaked secret %q: %q", secret, diff.UnifiedDiff)
		}
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("expected malicious diff.external NOT to execute, but %s exists", sentinel)
	}

	// 2. GitDiff on subdirectory refuses to walk up to parent .git above project_path
	if _, rpcErr := svc.GitDiff(context.Background(), sub); rpcErr == nil || (rpcErr.Code != protocol.ErrBadRequest && rpcErr.Code != protocol.ErrPathForbidden) {
		t.Fatalf("expected GitDiff on sub to refuse parent .git, got %v", rpcErr)
	}

	// 3. GitDiff on a parent repo outside allowed_roots when allowed_roots only includes sub
	subSvc := newTestService(t, sub)
	if _, rpcErr := subSvc.GitDiff(context.Background(), sub); rpcErr == nil || (rpcErr.Code != protocol.ErrBadRequest && rpcErr.Code != protocol.ErrPathForbidden) {
		t.Fatalf("expected GitDiff with allowed_roots=[sub] to refuse parent .git outside allowed_roots, got %v", rpcErr)
	}

	// 4. GitDiff on secret directory as project_path returns ErrPathForbidden
	if _, rpcErr := svc.GitDiff(context.Background(), filepath.Join(proj, "credentials")); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected GitDiff on credentials dir blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}
}

func TestListDirsSecurityAndMetadata(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	for _, sub := range []string{
		"beta",
		"Alpha/.git",
		".hidden-dir",
		".ssh",
		".actrl",
		"credentials",
		".envdir",
	} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", sub, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "plain.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write plain.txt: %v", err)
	}
	// Symlinks: escape outside root, secret target, dangling, and benign internal dir.
	if err := os.Symlink(outside, filepath.Join(root, "escape-link")); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, ".ssh"), filepath.Join(root, "ssh-link")); err != nil {
		t.Fatalf("symlink ssh-link: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, "dangling-link")); err != nil {
		t.Fatalf("symlink dangling: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "beta"), filepath.Join(root, "beta-link")); err != nil {
		t.Fatalf("symlink beta-link: %v", err)
	}

	svc := newTestService(t, root)
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks root: %v", err)
	}

	// 1. Default empty path falls back to allowed root when $HOME is outside allowed roots.
	resp, rpcErr := svc.ListDirs("", false)
	if rpcErr != nil {
		t.Fatalf("ListDirs empty path: %v", rpcErr)
	}
	if resp.CurrentPath != rootReal {
		t.Fatalf("CurrentPath = %q, want %q", resp.CurrentPath, rootReal)
	}
	if resp.ParentPath != "" {
		t.Fatalf("expected empty ParentPath at allowed root boundary, got %q", resp.ParentPath)
	}

	wantNames := []string{"Alpha", "beta", "beta-link"}
	if len(resp.Entries) != len(wantNames) {
		t.Fatalf("unexpected entries (showHidden=false): %+v", resp.Entries)
	}
	for i, want := range wantNames {
		if resp.Entries[i].Name != want {
			t.Fatalf("entry[%d] name=%q, want %q", i, resp.Entries[i].Name, want)
		}
	}
	if !resp.Entries[0].IsGitRepo || resp.Entries[1].IsGitRepo {
		t.Fatalf("unexpected IsGitRepo flags: %+v", resp.Entries)
	}

	// 2. showHidden=true reveals .hidden-dir, but STILL excludes .ssh, .actrl, .envdir, credentials, escape-link, ssh-link.
	respHidden, rpcErr := svc.ListDirs(root, true)
	if rpcErr != nil {
		t.Fatalf("ListDirs showHidden=true: %v", rpcErr)
	}
	names := make(map[string]bool, len(respHidden.Entries))
	for _, e := range respHidden.Entries {
		names[e.Name] = true
	}
	if !names[".hidden-dir"] {
		t.Fatalf("expected .hidden-dir visible when showHidden=true, got %+v", respHidden.Entries)
	}
	for _, forbidden := range []string{".ssh", ".actrl", ".envdir", "credentials", "escape-link", "ssh-link", "dangling-link", "plain.txt"} {
		if names[forbidden] {
			t.Fatalf("expected %q excluded from ListDirs, got %+v", forbidden, respHidden.Entries)
		}
	}

	// 3. Navigating into child reports ParentPath pointing back to rootReal.
	subResp, rpcErr := svc.ListDirs(filepath.Join(root, "Alpha"), false)
	if rpcErr != nil {
		t.Fatalf("ListDirs Alpha: %v", rpcErr)
	}
	if subResp.ParentPath != rootReal {
		t.Fatalf("expected ParentPath=%q, got %q", rootReal, subResp.ParentPath)
	}

	// 4. Direct access to sensitive/secret/outside/non-dir/relative/missing paths rejected.
	for _, forbidden := range []string{
		outside,
		filepath.Join(root, ".ssh"),
		filepath.Join(root, ".actrl"),
		filepath.Join(root, "credentials"),
		filepath.Join(root, ".envdir"),
		filepath.Join(root, "escape-link"),
		filepath.Join(root, "ssh-link"),
	} {
		if _, rpcErr := svc.ListDirs(forbidden, true); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected ERR_PATH_FORBIDDEN for %q, got %v", forbidden, rpcErr)
		}
	}
	if _, rpcErr := svc.ListDirs("relative/path", false); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for relative path, got %v", rpcErr)
	}
	if _, rpcErr := svc.ListDirs(filepath.Join(root, "plain.txt"), false); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for file path, got %v", rpcErr)
	}
	if _, rpcErr := svc.ListDirs(filepath.Join(root, "does-not-exist"), false); rpcErr == nil || rpcErr.Code != protocol.ErrNotFound {
		t.Fatalf("expected ERR_NOT_FOUND for missing dir, got %v", rpcErr)
	}

	// 5. File viewer (ListTree, ReadFile, GitDiff) rejects "/" and relative project paths.
	rootSvc := newTestService(t, "/")
	if _, rpcErr := rootSvc.ListTree("/", "", false); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ListTree('/') blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}
	if _, rpcErr := rootSvc.ListTree("relative/proj", "", false); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ListTree(relative) rejected with ERR_BAD_REQUEST, got %v", rpcErr)
	}
	// ListDirs('/') is allowed and omits sensitive system dirs (/etc, /dev, /proc, /sys).
	if fsRootResp, rpcErr := rootSvc.ListDirs("/", false); rpcErr != nil {
		t.Fatalf("expected ListDirs('/') allowed under '/', got %v", rpcErr)
	} else {
		for _, e := range fsRootResp.Entries {
			if e.Name == "etc" || e.Name == "dev" || e.Name == "proc" || e.Name == "sys" {
				t.Fatalf("ListDirs('/') leaked sensitive system dir %q", e.Name)
			}
		}
	}
	// Pre-symlink sensitive name inside project (symlink named .ssh -> benign dir) blocked by resolveSafePath.
	benignDir := filepath.Join(root, "Alpha")
	if err := os.WriteFile(filepath.Join(benignDir, "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("write ok.txt: %v", err)
	}
	sshAlias := filepath.Join(benignDir, ".ssh")
	if err := os.Symlink(filepath.Join(root, "beta"), sshAlias); err != nil {
		t.Fatalf("symlink .ssh alias: %v", err)
	}
	if _, rpcErr := svc.ListTree(benignDir, ".ssh", false); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected symlink named .ssh blocked in ListTree, got %v", rpcErr)
	}

	// 6. Tilde expansion in ListDirs works and still blocks sensitive targets like ~/.ssh.
	fakeHome := filepath.Join(root, "fakehome")
	if err := os.MkdirAll(filepath.Join(fakeHome, "work"), 0o755); err != nil {
		t.Fatalf("mkdir fakehome/work: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(fakeHome, ".ssh"), 0o700); err != nil {
		t.Fatalf("mkdir fakehome/.ssh: %v", err)
	}
	t.Setenv("HOME", fakeHome)
	tildeResp, rpcErr := svc.ListDirs("~/work", false)
	if rpcErr != nil || !strings.HasSuffix(tildeResp.CurrentPath, filepath.Join("fakehome", "work")) {
		t.Fatalf("expected ListDirs('~/work') to resolve fakehome/work, got %+v err=%v", tildeResp, rpcErr)
	}
	if _, rpcErr := svc.ListDirs("~/.ssh", true); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ListDirs('~/.ssh') blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}
	if _, rpcErr := svc.ListDirs("~/work/../.ssh", true); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ListDirs('~/work/../.ssh') blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}
}

func TestListDirsTruncationAndGitDiffExcludesSensitiveDirs(t *testing.T) {
	root := t.TempDir()
	manyDir := filepath.Join(root, "many")
	if err := os.MkdirAll(manyDir, 0o755); err != nil {
		t.Fatalf("mkdir many: %v", err)
	}
	for i := 0; i < MaxDirListEntries+5; i++ {
		sub := filepath.Join(manyDir, "dir-"+string(rune('a'+(i/26)%26))+string(rune('a'+i%26))+"-"+strings.Repeat("x", i/676))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatalf("mkdir sub %d: %v", i, err)
		}
	}
	svc := newTestService(t, root)
	resp, rpcErr := svc.ListDirs(manyDir, false)
	if rpcErr != nil {
		t.Fatalf("ListDirs many: %v", rpcErr)
	}
	if !resp.Truncated || len(resp.Entries) != MaxDirListEntries {
		t.Fatalf("expected truncated=%v len=%d, got truncated=%v len=%d", true, MaxDirListEntries, resp.Truncated, len(resp.Entries))
	}

	if _, err := exec.LookPath("git"); err != nil {
		return
	}
	repo := filepath.Join(root, "dotrepo")
	for _, d := range []string{".ssh", ".kube", ".actrl", ".config/gh"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(repo, "readme.txt"), []byte("v1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, ".ssh", "config"), []byte("Host old\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repo, ".kube", "config"), []byte("token: old-kube\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repo, ".actrl", "config.yaml"), []byte("machine_id: old\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repo, ".config", "gh", "hosts.yml"), []byte("oauth_token: old-gh\n"), 0o600)
	runGit("add", ".")
	runGit("commit", "-m", "init")

	_ = os.WriteFile(filepath.Join(repo, "readme.txt"), []byte("v2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, ".ssh", "config"), []byte("Host SECRET_SSH_HOST\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repo, ".kube", "config"), []byte("token: SECRET_KUBE_TOKEN\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repo, ".actrl", "config.yaml"), []byte("machine_id: SECRET_ACTRL\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repo, ".config", "gh", "hosts.yml"), []byte("oauth_token: SECRET_GH_TOKEN\n"), 0o600)

	diff, rpcErr := svc.GitDiff(context.Background(), repo)
	if rpcErr != nil {
		t.Fatalf("GitDiff(repo): %v", rpcErr)
	}
	if !strings.Contains(diff.UnifiedDiff, "+v2") {
		t.Fatalf("expected normal file diff present, got %+v", diff)
	}
	for _, secret := range []string{".ssh", "SECRET_SSH_HOST", ".kube", "SECRET_KUBE_TOKEN", ".actrl", "SECRET_ACTRL", "hosts.yml", "SECRET_GH_TOKEN"} {
		if strings.Contains(diff.StatusShort, secret) || strings.Contains(diff.DiffStat, secret) || strings.Contains(diff.UnifiedDiff, secret) {
			t.Fatalf("GitDiff leaked sensitive directory content %q: %+v", secret, diff)
		}
	}
}
