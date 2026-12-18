package files

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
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
		".hydra",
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
	for _, forbidden := range []string{".ssh", ".hydra", ".actrl", ".envdir", "credentials", "escape-link", "ssh-link", "dangling-link", "plain.txt"} {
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
		filepath.Join(root, ".hydra"),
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

func TestSearchFilesRankingAndSecurity(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	outside := t.TempDir()

	for _, d := range []string{
		"src/components",
		"docs",
		"node_modules/pkg",
		".git/objects",
		".ssh",
		"credentials",
	} {
		if err := os.MkdirAll(filepath.Join(proj, d), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	filesToWrite := map[string]string{
		"README.md":                      "hello",
		"src/app.ts":                     "export const a = 1;",
		"src/components/AppBar.tsx":      "export const AppBar = () => null;",
		"docs/app-guide.md":              "guide",
		".env":                           "SECRET=1",
		"src/server.key":                 "KEY",
		".ssh/id_rsa":                    "SSH",
		"credentials/tok.json":           "{}",
		"node_modules/pkg/app.ts":        "ignored",
		".git/objects/app":               "ignored",
	}
	for rel, body := range filesToWrite {
		if err := os.WriteFile(filepath.Join(proj, rel), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "leak.ts"), []byte("leak"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	_ = os.Symlink(filepath.Join(outside, "leak.ts"), filepath.Join(proj, "src", "escape.ts"))
	_ = os.Symlink(filepath.Join(proj, ".env"), filepath.Join(proj, "src", "env-alias.txt"))

	svc := newTestService(t, root)

	// Query matching "app" ranks basename prefix/contains ahead of deeper/substring paths,
	// and never leaks secrets, ignored dirs, or symlink escapes.
	res, rpcErr := svc.SearchFiles(proj, "app", 10)
	if rpcErr != nil {
		t.Fatalf("SearchFiles: %v", rpcErr)
	}
	if len(res.Entries) != 3 {
		t.Fatalf("expected 3 matches for 'app', got %+v", res.Entries)
	}
	if res.Entries[0].Path != "src/app.ts" {
		t.Fatalf("expected src/app.ts ranked first, got %+v", res.Entries)
	}

	// Empty query lists all safe project files but excludes every secret/ignored/escape file.
	all, rpcErr := svc.SearchFiles(proj, "", 50)
	if rpcErr != nil {
		t.Fatalf("SearchFiles empty: %v", rpcErr)
	}
	for _, e := range all.Entries {
		for _, forbidden := range []string{".env", "server.key", "id_rsa", "credentials", "node_modules", ".git", "escape.ts", "env-alias.txt"} {
			if strings.Contains(e.Path, forbidden) {
				t.Fatalf("SearchFiles leaked forbidden file %q in %+v", e.Path, all.Entries)
			}
		}
	}
	if len(all.Entries) != 4 {
		t.Fatalf("expected 4 safe files, got %+v", all.Entries)
	}

	// Limit truncation sets Truncated=true.
	lim, rpcErr := svc.SearchFiles(proj, "", 2)
	if rpcErr != nil {
		t.Fatalf("SearchFiles limit=2: %v", rpcErr)
	}
	if !lim.Truncated || len(lim.Entries) != 2 {
		t.Fatalf("expected truncated=true len=2, got %+v", lim)
	}
}

func TestResolveContextFileHybridAndGuards(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, "src"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	smallBody := "line1\nline2\nline3\nline4\nline5"
	if err := os.WriteFile(filepath.Join(proj, "src", "small.go"), []byte(smallBody), 0o644); err != nil {
		t.Fatalf("write small.go: %v", err)
	}
	largeBody := strings.Repeat("abcdef0123456789\n", 5000) // ~85 KiB > 64 KiB
	if err := os.WriteFile(filepath.Join(proj, "src", "large.txt"), []byte(largeBody), 0o644); err != nil {
		t.Fatalf("write large.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "src", "bin.dat"), []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0xff}, 0o644); err != nil {
		t.Fatalf("write bin.dat: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".env"), []byte("TOKEN=secret"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "ext.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatalf("write ext.txt: %v", err)
	}
	_ = os.Symlink(filepath.Join(outside, "ext.txt"), filepath.Join(proj, "src", "escape.txt"))

	svc := newTestService(t, root)

	// 1. Small file auto-embeds with text MIME and file:// URI.
	cf, rpcErr := svc.ResolveContextFile(proj, "src/small.go", 0, 0, DefaultContextEmbedBytes)
	if rpcErr != nil {
		t.Fatalf("ResolveContextFile small.go: %v", rpcErr)
	}
	if cf.Mode != "embedded" || cf.Content != smallBody || cf.MIMEType != "text/x-go" || !strings.HasPrefix(cf.URI, "file://") {
		t.Fatalf("unexpected small context file: %+v", cf)
	}

	// 2. Line range embeds only requested lines with #Lstart-Lend URI fragment.
	sliceCF, rpcErr := svc.ResolveContextFile(proj, "src/small.go", 2, 4, DefaultContextEmbedBytes)
	if rpcErr != nil {
		t.Fatalf("ResolveContextFile line slice: %v", rpcErr)
	}
	if sliceCF.Mode != "embedded" || sliceCF.Content != "line2\nline3\nline4" || !strings.HasSuffix(sliceCF.URI, "#L2-L4") {
		t.Fatalf("unexpected line slice context file: %+v", sliceCF)
	}

	// 3. Large file (>64 KiB) auto-downgrades to link without embedding content.
	largeCF, rpcErr := svc.ResolveContextFile(proj, "src/large.txt", 0, 0, DefaultContextEmbedBytes)
	if rpcErr != nil {
		t.Fatalf("ResolveContextFile large.txt: %v", rpcErr)
	}
	if largeCF.Mode != "link" || largeCF.Content != "" {
		t.Fatalf("expected large.txt downgraded to link, got %+v", largeCF)
	}

	// 4. Line slice inside a large file still embeds when slice <= 64 KiB.
	largeSlice, rpcErr := svc.ResolveContextFile(proj, "src/large.txt", 10, 12, DefaultContextEmbedBytes)
	if rpcErr != nil {
		t.Fatalf("ResolveContextFile large.txt slice: %v", rpcErr)
	}
	if largeSlice.Mode != "embedded" || strings.Count(largeSlice.Content, "\n") != 2 || !strings.HasSuffix(largeSlice.URI, "#L10-L12") {
		t.Fatalf("expected large.txt small line slice embedded, got %+v", largeSlice)
	}

	// 5. maxEmbedBytes == 0 forces link mode (used when total prompt embed budget exhausted).
	forcedLink, rpcErr := svc.ResolveContextFile(proj, "src/small.go", 0, 0, 0)
	if rpcErr != nil {
		t.Fatalf("ResolveContextFile forced link: %v", rpcErr)
	}
	if forcedLink.Mode != "link" || forcedLink.Content != "" {
		t.Fatalf("expected link mode when maxEmbedBytes=0, got %+v", forcedLink)
	}

	// 6. Security & validation errors: secret, symlink escape, binary, invalid line range.
	if _, rpcErr := svc.ResolveContextFile(proj, ".env", 0, 0, DefaultContextEmbedBytes); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for .env, got %v", rpcErr)
	}
	if _, rpcErr := svc.ResolveContextFile(proj, "src/escape.txt", 0, 0, DefaultContextEmbedBytes); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for symlink escape, got %v", rpcErr)
	}
	if _, rpcErr := svc.ResolveContextFile(proj, "src/bin.dat", 0, 0, DefaultContextEmbedBytes); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for binary file, got %v", rpcErr)
	}
	if _, rpcErr := svc.ResolveContextFile(proj, "src/small.go", 10, 12, DefaultContextEmbedBytes); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for start_line > line count, got %v", rpcErr)
	}
	if _, rpcErr := svc.ResolveContextFile(proj, "src/small.go", 4, 2, DefaultContextEmbedBytes); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for end_line < start_line, got %v", rpcErr)
	}
}

func TestOpenRootStepByStepBlocksIntermediateSymlinkTOCTOU(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	outside := t.TempDir()

	if err := os.MkdirAll(filepath.Join(proj, "sub", "deep"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "stolen.txt"), []byte("secret-outside\n"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "sub", "deep", "ok.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatalf("write ok: %v", err)
	}

	projReal, err := filepath.EvalSymlinks(proj)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	// Normal step-by-step open succeeds.
	f, rpcErr := openFileStepByStep(projReal, filepath.Join("sub", "deep", "ok.txt"))
	if rpcErr != nil {
		t.Fatalf("expected normal openFileStepByStep to succeed, got %v", rpcErr)
	}
	_ = f.Close()

	// Simulate TOCTOU swap: replace intermediate directory "sub" with a symlink to outside.
	if err := os.RemoveAll(filepath.Join(projReal, "sub")); err != nil {
		t.Fatalf("remove sub: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(projReal, "sub")); err != nil {
		t.Fatalf("symlink sub: %v", err)
	}

	if _, rpcErr := openFileStepByStep(projReal, filepath.Join("sub", "stolen.txt")); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN on intermediate symlink swap in openFileStepByStep, got %v", rpcErr)
	}
	if dirRoot, rpcErr := openDirRootStepByStep(projReal, "sub"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		if dirRoot != nil {
			_ = dirRoot.Close()
		}
		t.Fatalf("expected ERR_PATH_FORBIDDEN on intermediate symlink swap in openDirRootStepByStep, got %v", rpcErr)
	}
}

func TestGitConfigBlockedEvenWithIncludeIgnored(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".git", "config"), []byte("[remote \"origin\"]\n\turl = https://token@example.com/repo.git\n"), 0o600); err != nil {
		t.Fatalf("write .git/config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatalf("write .git/HEAD: %v", err)
	}

	svc := newTestService(t, root)

	// Even with includeIgnored=true, .git/config must be omitted from ListTree.
	entries, rpcErr := svc.ListTree(proj, ".git", true)
	if rpcErr != nil {
		t.Fatalf("ListTree(.git, includeIgnored=true): %v", rpcErr)
	}
	foundHead := false
	for _, e := range entries {
		if e.Name == "config" || e.Path == ".git/config" {
			t.Fatalf(".git/config must never appear in ListTree even with includeIgnored=true: %+v", entries)
		}
		if e.Name == "HEAD" {
			foundHead = true
		}
	}
	if !foundHead {
		t.Fatalf("expected .git/HEAD to be listed when includeIgnored=true, got %+v", entries)
	}

	// Direct ReadFile and ResolveContextFile on .git/config must be blocked.
	if _, rpcErr := svc.ReadFile(proj, ".git/config"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for ReadFile(.git/config), got %v", rpcErr)
	}
	if _, rpcErr := svc.ResolveContextFile(proj, ".git/config", 0, 0, DefaultContextEmbedBytes); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for ResolveContextFile(.git/config), got %v", rpcErr)
	}
}

func TestGitDiffRejectsExternalGitDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	outside := t.TempDir()
	extGitDir := filepath.Join(outside, "evil-gitdir")

	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}
	if err := os.MkdirAll(extGitDir, 0o755); err != nil {
		t.Fatalf("mkdir extGitDir: %v", err)
	}
	cmd := exec.Command("git", "init", "--bare", extGitDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v (%s)", err, string(out))
	}
	if err := os.WriteFile(filepath.Join(proj, ".git"), []byte("gitdir: "+extGitDir+"\n"), 0o644); err != nil {
		t.Fatalf("write .git file: %v", err)
	}

	svc := newTestService(t, root)
	if _, rpcErr := svc.GitDiff(context.Background(), proj); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for external gitdir:, got %v", rpcErr)
	}
}

func TestListDirsUnrestrictedRootWarningAndAdditiveGlobs(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}

	// Scoped root: UnrestrictedRootWarning must be false.
	scopedSvc := newTestService(t, root)
	resp, rpcErr := scopedSvc.ListDirs(root, false)
	if rpcErr != nil {
		t.Fatalf("ListDirs(scoped): %v", rpcErr)
	}
	if resp.UnrestrictedRootWarning {
		t.Fatalf("expected UnrestrictedRootWarning=false for scoped root, got true")
	}

	// Root "/" in allowed_roots: UnrestrictedRootWarning must be true.
	unrestrictedSvc := newTestService(t, string(filepath.Separator))
	uResp, rpcErr := unrestrictedSvc.ListDirs(root, false)
	if rpcErr != nil {
		t.Fatalf("ListDirs(unrestricted): %v", rpcErr)
	}
	if !uResp.UnrestrictedRootWarning {
		t.Fatalf("expected UnrestrictedRootWarning=true when filesystem root is allowed")
	}

	// Additive secretGlobs must not replace built-in rules, and nil guard fails closed.
	if err := os.WriteFile(filepath.Join(proj, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "app.secret"), []byte("CUSTOM=1\n"), 0o600); err != nil {
		t.Fatalf("write app.secret: %v", err)
	}
	pub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	g, err := guard.New(&config.Config{
		MachineID:    "m1",
		OwnerPubKey:  crypto.EncodePublicKey(pub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}, "")
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	extraSvc := NewService(g, []string{"*.secret"})
	if _, rpcErr := extraSvc.ReadFile(proj, ".env"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected built-in .env still blocked with extra secretGlobs, got %v", rpcErr)
	}
	if _, rpcErr := extraSvc.ReadFile(proj, "app.secret"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected extra *.secret blocked, got %v", rpcErr)
	}

	nilSvc := NewService(nil, nil)
	if _, rpcErr := nilSvc.ReadFile(proj, "app.secret"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected nil guard to fail closed on ReadFile, got %v", rpcErr)
	}
	if _, rpcErr := nilSvc.ListDirs(root, false); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected nil guard to fail closed on ListDirs, got %v", rpcErr)
	}
}

func makeAVIFBox(major string, compat ...string) []byte {
	boxSize := uint32(16 + len(compat)*4)
	buf := make([]byte, boxSize)
	binary.BigEndian.PutUint32(buf[0:4], boxSize)
	copy(buf[4:8], "ftyp")
	copy(buf[8:12], major)
	// minor version = 0 at bytes 12..16
	for i, c := range compat {
		copy(buf[16+i*4:20+i*4], c)
	}
	// Append dummy binary mdat payload
	return append(buf, 0x00, 0x00, 0x00, 0x08, 'm', 'd', 'a', 't', 0x00, 0xff)
}

func TestReadFileSafeBinaryMediaAndSVG(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "repo")
	outside := t.TempDir()
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}

	validMedia := []struct {
		name     string
		data     []byte
		wantMIME string
	}{
		{
			name:     "sample.png",
			data:     append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, 0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R', 0xff),
			wantMIME: "image/png",
		},
		{
			name:     "photo.jpg",
			data:     []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01},
			wantMIME: "image/jpeg",
		},
		{
			name:     "anim87.gif",
			data:     []byte{'G', 'I', 'F', '8', '7', 'a', 0x01, 0x00, 0x01, 0x00, 0x00},
			wantMIME: "image/gif",
		},
		{
			name:     "anim89.gif",
			data:     []byte{'G', 'I', 'F', '8', '9', 'a', 0x01, 0x00, 0x01, 0x00, 0x80},
			wantMIME: "image/gif",
		},
		{
			name:     "pic.webp",
			data:     []byte{'R', 'I', 'F', 'F', 0x10, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P', 'V', 'P', '8', ' ', 0x00},
			wantMIME: "image/webp",
		},
		{
			name:     "bitmap.bmp",
			data:     []byte{'B', 'M', 0x1e, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x1a, 0x00},
			wantMIME: "image/bmp",
		},
		{
			name:     "UPPER.BMP",
			data:     []byte{'B', 'M', 0x00, 0x00, 0x01, 0x02},
			wantMIME: "image/bmp",
		},
		{
			name:     "favicon.ico",
			data:     []byte{0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x10, 0x10, 0x00, 0x00},
			wantMIME: "image/x-icon",
		},
		{
			name:     "major.avif",
			data:     makeAVIFBox("avif", "mif1"),
			wantMIME: "image/avif",
		},
		{
			name:     "seq.avif",
			data:     makeAVIFBox("avis", "mif1"),
			wantMIME: "image/avif",
		},
		{
			name:     "compat.avif",
			data:     makeAVIFBox("mif1", "miaf", "avif"),
			wantMIME: "image/avif",
		},
		{
			name:     "doc.pdf",
			data:     append([]byte("%PDF-1.7\n%"), 0xe2, 0xe3, 0xcf, 0xd3, '\n', 0x00, '%', '%', 'E', 'O', 'F'),
			wantMIME: "application/pdf",
		},
		{
			// > 1 MiB (text limit) but <= 10 MiB (binary media limit)
			name:     "medium.png",
			data:     append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0x00, 0xab}, (MaxFileReadBytes/2)+1024)...),
			wantMIME: "image/png",
		},
	}

	for _, tc := range validMedia {
		if err := os.WriteFile(filepath.Join(proj, tc.name), tc.data, 0o644); err != nil {
			t.Fatalf("write %s: %v", tc.name, err)
		}
	}

	svc := newTestService(t, root)

	// 1. All allowlisted binary media formats decode cleanly with canonical MIME and base64 encoding.
	for _, tc := range validMedia {
		res, rpcErr := svc.ReadFile(proj, tc.name)
		if rpcErr != nil {
			t.Fatalf("ReadFile(%s) failed: %v", tc.name, rpcErr)
		}
		if res.Encoding != "base64" {
			t.Fatalf("ReadFile(%s) encoding=%q, want base64", tc.name, res.Encoding)
		}
		if res.MIMEType != tc.wantMIME {
			t.Fatalf("ReadFile(%s) mime_type=%q, want %q", tc.name, res.MIMEType, tc.wantMIME)
		}
		if res.Truncated {
			t.Fatalf("ReadFile(%s) unexpectedly truncated", tc.name)
		}
		if res.Size != int64(len(tc.data)) {
			t.Fatalf("ReadFile(%s) size=%d, want %d", tc.name, res.Size, len(tc.data))
		}
		decoded, err := base64.StdEncoding.DecodeString(res.Content)
		if err != nil {
			t.Fatalf("ReadFile(%s) invalid base64: %v", tc.name, err)
		}
		if !bytes.Equal(decoded, tc.data) {
			t.Fatalf("ReadFile(%s) decoded bytes mismatch (got %d bytes, want %d bytes)", tc.name, len(decoded), len(tc.data))
		}
	}

	// 2. Plain text starting with "BM" without .bmp extension is treated as UTF-8 text, not BMP.
	bmText := "BM: Benchmark notes\nline 2\n"
	if err := os.WriteFile(filepath.Join(proj, "bm_notes.txt"), []byte(bmText), 0o644); err != nil {
		t.Fatalf("write bm_notes.txt: %v", err)
	}
	bmRes, rpcErr := svc.ReadFile(proj, "bm_notes.txt")
	if rpcErr != nil {
		t.Fatalf("ReadFile(bm_notes.txt): %v", rpcErr)
	}
	if bmRes.Encoding != "" || bmRes.MIMEType != "" || bmRes.Content != bmText || bmRes.Truncated {
		t.Fatalf("expected bm_notes.txt as plain text, got %+v", bmRes)
	}

	// 3. Spoofed extensions and non-allowlisted binary files are rejected with ERR_BAD_REQUEST.
	mp4WithAvifMdat := make([]byte, 20)
	binary.BigEndian.PutUint32(mp4WithAvifMdat[0:4], 20)
	copy(mp4WithAvifMdat[4:8], "ftyp")
	copy(mp4WithAvifMdat[8:12], "isom")
	copy(mp4WithAvifMdat[16:20], "mp41")
	mp4WithAvifMdat = append(mp4WithAvifMdat, 0x00, 0x00, 0x00, 0x0c, 'm', 'd', 'a', 't', 'a', 'v', 'i', 'f', 0x00)

	rejectedBinaries := map[string][]byte{
		"fake.png":        {0x00, 0x01, 0x02, 0x03, 0xff, 0xfe},
		"zip_as.png":      {'P', 'K', 0x03, 0x04, 0x14, 0x00, 0x00, 0x00},
		"elf_as.png":      {0x7f, 'E', 'L', 'F', 0x02, 0x01, 0x01, 0x00},
		"fake.pdf":        {0x00, '%', 'P', 'D', 'F', '-', 0xff},
		"fake.avif":       mp4WithAvifMdat,
		"archive.zip":     {'P', 'K', 0x03, 0x04, 0x00, 0x00},
		"state.db":        append([]byte("SQLite format 3"), 0x00, 0x10, 0x00),
		"random.bin":      {0xde, 0xad, 0xbe, 0xef, 0x00, 0xff},
		"invalid_utf8.md": []byte("hello \xff\xfe"),
	}
	for name, data := range rejectedBinaries {
		if err := os.WriteFile(filepath.Join(proj, name), data, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if res, rpcErr := svc.ReadFile(proj, name); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected %s rejected with ERR_BAD_REQUEST, got res=%+v err=%v", name, res, rpcErr)
		}
	}

	// 4. Exact 10 MiB allowlisted binary succeeds, while > 10 MiB returns ERR_BAD_REQUEST without truncation.
	exactPNG := make([]byte, MaxBinaryFileReadBytes)
	copy(exactPNG, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	if err := os.WriteFile(filepath.Join(proj, "exact_10m.png"), exactPNG, 0o644); err != nil {
		t.Fatalf("write exact_10m.png: %v", err)
	}
	exactRes, rpcErr := svc.ReadFile(proj, "exact_10m.png")
	if rpcErr != nil {
		t.Fatalf("ReadFile(exact_10m.png) failed: %v", rpcErr)
	}
	if exactRes.Encoding != "base64" || exactRes.MIMEType != "image/png" || exactRes.Truncated || exactRes.Size != MaxBinaryFileReadBytes {
		t.Fatalf("unexpected exact 10 MiB response: encoding=%q mime=%q truncated=%v size=%d", exactRes.Encoding, exactRes.MIMEType, exactRes.Truncated, exactRes.Size)
	}
	if len(exactRes.Content) != base64.StdEncoding.EncodedLen(MaxBinaryFileReadBytes) {
		t.Fatalf("unexpected exact 10 MiB base64 length: got %d, want %d", len(exactRes.Content), base64.StdEncoding.EncodedLen(MaxBinaryFileReadBytes))
	}

	oversizedPNG := make([]byte, MaxBinaryFileReadBytes+1)
	copy(oversizedPNG, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	if err := os.WriteFile(filepath.Join(proj, "huge.png"), oversizedPNG, 0o644); err != nil {
		t.Fatalf("write huge.png: %v", err)
	}
	if res, rpcErr := svc.ReadFile(proj, "huge.png"); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected huge.png (>10 MiB) rejected with ERR_BAD_REQUEST, got res=%+v err=%v", res, rpcErr)
	}

	// 5. SVG returns UTF-8 text with mime_type image/svg+xml (and binary .svg is still rejected).
	svgBody := `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"><circle cx="8" cy="8" r="6"/></svg>`
	if err := os.WriteFile(filepath.Join(proj, "icon.svg"), []byte(svgBody), 0o644); err != nil {
		t.Fatalf("write icon.svg: %v", err)
	}
	svgRes, rpcErr := svc.ReadFile(proj, "icon.svg")
	if rpcErr != nil {
		t.Fatalf("ReadFile(icon.svg): %v", rpcErr)
	}
	if svgRes.Encoding != "" || svgRes.MIMEType != "image/svg+xml" || svgRes.Content != svgBody || svgRes.Truncated {
		t.Fatalf("unexpected SVG response: %+v", svgRes)
	}

	if err := os.WriteFile(filepath.Join(proj, "not_really.svg"), []byte("just plain text"), 0o644); err != nil {
		t.Fatalf("write not_really.svg: %v", err)
	}
	plainSvgRes, rpcErr := svc.ReadFile(proj, "not_really.svg")
	if rpcErr != nil {
		t.Fatalf("ReadFile(not_really.svg): %v", rpcErr)
	}
	if plainSvgRes.MIMEType != "" || plainSvgRes.Encoding != "" {
		t.Fatalf("expected non-SVG .svg text file to omit image/svg+xml, got %+v", plainSvgRes)
	}

	// 6. Secret binary files and symlinks escaping project remain blocked with ERR_PATH_FORBIDDEN.
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01}
	for _, secretName := range []string{".env.png", "secret.key"} {
		if err := os.WriteFile(filepath.Join(proj, secretName), pngBytes, 0o600); err != nil {
			t.Fatalf("write %s: %v", secretName, err)
		}
		if _, rpcErr := svc.ReadFile(proj, secretName); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected secret binary %s blocked with ERR_PATH_FORBIDDEN, got %v", secretName, rpcErr)
		}
	}
	outsidePNG := filepath.Join(outside, "leak.png")
	if err := os.WriteFile(outsidePNG, pngBytes, 0o600); err != nil {
		t.Fatalf("write outside leak.png: %v", err)
	}
	if err := os.Symlink(outsidePNG, filepath.Join(proj, "escape.png")); err != nil {
		t.Fatalf("symlink escape.png: %v", err)
	}
	if _, rpcErr := svc.ReadFile(proj, "escape.png"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected symlink escape.png blocked with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}

	// 7. ResolveContextFile still rejects binary PNG and PDF files (unchanged behavior).
	for _, mediaFile := range []string{"sample.png", "doc.pdf"} {
		if _, rpcErr := svc.ResolveContextFile(proj, mediaFile, 0, 0, DefaultContextEmbedBytes); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected ResolveContextFile(%s) rejected with ERR_BAD_REQUEST, got %v", mediaFile, rpcErr)
		}
	}
}

func TestFileServiceBlocksAccountsVault(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "repo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	svc := newTestService(t, home)

	for _, dirName := range []string{".hydra", ".actrl"} {
		credDir := filepath.Join(home, dirName, "accounts", "codex", "acc-1")
		if err := os.MkdirAll(credDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", credDir, err)
		}
		credPath := filepath.Join(credDir, "credential.dat")
		if err := os.WriteFile(credPath, []byte(`{"tokens":{"refresh_token":"super-secret"}}`), 0o600); err != nil {
			t.Fatalf("write %s: %v", credPath, err)
		}

		// Direct read via home root must be rejected with ERR_PATH_FORBIDDEN.
		if _, rpcErr := svc.ReadFile(home, filepath.Join(dirName, "accounts", "codex", "acc-1", "credential.dat")); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected direct read of %s/accounts blocked with ERR_PATH_FORBIDDEN, got %v", dirName, rpcErr)
		}

		// Direct read treating the vault dir itself as project root must also be rejected.
		if _, rpcErr := svc.ReadFile(filepath.Join(home, dirName, "accounts"), filepath.Join("codex", "acc-1", "credential.dat")); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected vault-rooted read of %s/accounts blocked with ERR_PATH_FORBIDDEN, got %v", dirName, rpcErr)
		}

		// Symlink from inside allowed project pointing into vault must be rejected.
		linkName := "leak_" + strings.TrimPrefix(dirName, ".") + ".json"
		if err := os.Symlink(credPath, filepath.Join(proj, linkName)); err != nil {
			t.Fatalf("symlink %s: %v", linkName, err)
		}
		if _, rpcErr := svc.ReadFile(proj, linkName); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected symlink read of %s/accounts blocked with ERR_PATH_FORBIDDEN, got %v", dirName, rpcErr)
		}
	}
}
