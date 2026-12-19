package promptinput

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func makeValidPNGBase64(t *testing.T) (string, int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 0x33, G: 0x66, B: 0x99, A: 0xff})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	raw := buf.Bytes()
	return base64.StdEncoding.EncodeToString(raw), len(raw)
}

func TestResolveImagesValidation(t *testing.T) {
	pngB64, pngLen := makeValidPNGBase64(t)

	// Valid PNG succeeds and records canonical base64 + SizeBytes.
	imgs, rpcErr := ResolveImages([]protocol.PromptAttachment{
		{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: " ok.png "},
	})
	if rpcErr != nil {
		t.Fatalf("ResolveImages valid PNG failed: %+v", rpcErr)
	}
	if len(imgs) != 1 || imgs[0].SizeBytes != pngLen || imgs[0].Name != "ok.png" || imgs[0].MIMEType != "image/png" {
		t.Fatalf("unexpected resolved image: %+v", imgs)
	}

	// Spoofed MIME (PNG bytes declared as image/jpeg) must fail magic-byte check.
	if _, rpcErr := ResolveImages([]protocol.PromptAttachment{
		{Type: "image", MIMEType: "image/jpeg", DataBase64: pngB64},
	}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest || !strings.Contains(rpcErr.Message, "mismatch") {
		t.Fatalf("expected MIME mismatch ERR_BAD_REQUEST, got %+v", rpcErr)
	}

	// Disallowed MIME (image/svg+xml) rejected.
	svgB64 := base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`))
	if _, rpcErr := ResolveImages([]protocol.PromptAttachment{
		{Type: "image", MIMEType: "image/svg+xml", DataBase64: svgB64},
	}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected SVG rejection, got %+v", rpcErr)
	}

	// Whitespace in base64 rejected.
	if _, rpcErr := ResolveImages([]protocol.PromptAttachment{
		{Type: "image", MIMEType: "image/png", DataBase64: pngB64[:4] + "\n" + pngB64[4:]},
	}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected whitespace base64 rejection, got %+v", rpcErr)
	}

	// Too many images (> 4) rejected.
	five := make([]protocol.PromptAttachment, 5)
	for i := range five {
		five[i] = protocol.PromptAttachment{Type: "image", MIMEType: "image/png", DataBase64: pngB64}
	}
	if _, rpcErr := ResolveImages(five); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected >4 images rejection, got %+v", rpcErr)
	}

	// Single image exceeding 2 MiB rejected.
	oversized := make([]byte, MaxSingleImageBytes+1)
	if _, rpcErr := ResolveImages([]protocol.PromptAttachment{
		{Type: "image", MIMEType: "image/png", DataBase64: base64.StdEncoding.EncodeToString(oversized)},
	}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected >2MiB image rejection, got %+v", rpcErr)
	}
}

func TestResolveProjectFilesGuards(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	if err := os.WriteFile(filepath.Join(root, "hello.ts"), []byte("export const x = 1;\nexport const y = 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "id_rsa"), []byte("PRIVATE KEY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "escape.txt")
	if err := os.WriteFile(outsideFile, []byte("secret outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(root, "escape-link.txt")); err != nil {
		t.Fatal(err)
	}

	pub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}
	g, err := guard.New(&config.Config{
		MachineID:    "m-test",
		OwnerPubKey:  crypto.EncodePublicKey(pub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	svc := files.NewService(g, config.DefaultSecretDenyGlobs())

	// 0-workspace (empty projectPath) rejected with ERR_BAD_REQUEST.
	if _, rpcErr := ResolveProjectFiles(svc, "", []protocol.PromptAttachment{
		{Type: "project_file", Path: "hello.ts"},
	}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected empty projectPath ERR_BAD_REQUEST, got %+v", rpcErr)
	}

	// Normal file embeds cleanly.
	resolved, rpcErr := ResolveProjectFiles(svc, root, []protocol.PromptAttachment{
		{Type: "project_file", Path: "hello.ts", StartLine: 1, EndLine: 2},
	})
	if rpcErr != nil {
		t.Fatalf("ResolveProjectFiles valid file failed: %+v", rpcErr)
	}
	if len(resolved) != 1 || resolved[0].Mode != "embedded" || !strings.Contains(resolved[0].Content, "export const x = 1;") {
		t.Fatalf("unexpected resolved file: %+v", resolved)
	}

	// Secret files (.env, id_rsa) and symlink escape blocked with ERR_PATH_FORBIDDEN.
	for _, blocked := range []string{".env", "id_rsa", "escape-link.txt", "../escape.txt"} {
		if _, rpcErr := ResolveProjectFiles(svc, root, []protocol.PromptAttachment{
			{Type: "project_file", Path: blocked},
		}); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected ERR_PATH_FORBIDDEN for %q, got %+v", blocked, rpcErr)
		}
	}

	// Unknown attachment type rejected in Resolve.
	if _, rpcErr := Resolve(svc, root, "hi", []protocol.PromptAttachment{
		{Type: "executable"},
	}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for unknown attachment type, got %+v", rpcErr)
	}
}
