package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type tarItem struct {
	Name     string
	Typeflag byte
	Body     []byte
	Linkname string
	Mode     int64
}

func makeTarGz(t *testing.T, items []tarItem) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, it := range items {
		tf := it.Typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := it.Mode
		if mode == 0 {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     it.Name,
			Typeflag: tf,
			Mode:     mode,
			Size:     int64(len(it.Body)),
			Linkname: it.Linkname,
		}
		if tf != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar write header %s: %v", it.Name, err)
		}
		if tf == tar.TypeReg && len(it.Body) > 0 {
			if _, err := tw.Write(it.Body); err != nil {
				t.Fatalf("tar write body %s: %v", it.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

func fakeExecutableScript(marker string, exitCode int) []byte {
	return []byte(fmt.Sprintf("#!/bin/sh\necho %q\nexit %d\n", marker, exitCode))
}

func writeFakeBinary(t *testing.T, p string, content []byte) {
	t.Helper()
	if err := os.WriteFile(p, content, 0o755); err != nil {
		t.Fatalf("write fake binary %s: %v", p, err)
	}
}

func TestUpdaterApplyHubHappyPath(t *testing.T) {
	binDir := t.TempDir()
	hubBin := filepath.Join(binDir, "hub")
	oldBytes := fakeExecutableScript("hub-old-v0.1.0", 0)
	newBytes := fakeExecutableScript("hub-new-v0.2.0", 0)
	writeFakeBinary(t, hubBin, oldBytes)

	archiveBytes, archiveSHA := makeTarGz(t, []tarItem{
		{Name: "hub", Body: newBytes},
	})

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/releases/download/v0.2.0/hydra-hub.tar.gz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(archiveBytes)
	}))
	defer srv.Close()

	var capturedPlan RestartPlan
	restartCalls := 0
	upd := New(Options{
		Role:                 RoleHub,
		BinaryPath:           hubBin,
		HealthURL:            "http://127.0.0.1:8080/healthz",
		RestartDelay:         2 * time.Second,
		LogPath:              filepath.Join(binDir, "self-update.log"),
		HTTPClient:           srv.Client(),
		AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		RestartFn: func(ctx context.Context, plan RestartPlan) error {
			restartCalls++
			capturedPlan = plan
			return nil
		},
	})

	res, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.2.0",
		Commit:   "abcdef1234567",
		AssetURL: srv.URL + "/releases/download/v0.2.0/hydra-hub.tar.gz",
		SHA256:   archiveSHA,
	})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if res.Status != "restarting" || res.TargetVersion != "v0.2.0" || res.BackupPath != hubBin+".bak" {
		t.Fatalf("unexpected Apply result: %+v", res)
	}
	if restartCalls != 1 {
		t.Fatalf("expected RestartFn called once, got %d", restartCalls)
	}
	if capturedPlan.Role != RoleHub || capturedPlan.BinaryPath != hubBin || capturedPlan.BackupPath != hubBin+".bak" || capturedPlan.HealthURL != "http://127.0.0.1:8080/healthz" || capturedPlan.Delay != 2*time.Second || capturedPlan.PreserveDetachedChildren {
		t.Fatalf("unexpected RestartPlan: %+v", capturedPlan)
	}

	gotNew, err := os.ReadFile(hubBin)
	if err != nil || !bytes.Equal(gotNew, newBytes) {
		t.Fatalf("expected hub binary swapped to new bytes, err=%v", err)
	}
	gotBak, err := os.ReadFile(hubBin + ".bak")
	if err != nil || !bytes.Equal(gotBak, oldBytes) {
		t.Fatalf("expected hub.bak to match old bytes, err=%v", err)
	}
}

func TestUpdaterApplyAgentHappyPathWithCompanionHydraAndLegacyActrl(t *testing.T) {
	for _, tc := range []struct {
		name     string
		compName string
		tarName  string
	}{
		{name: "hydra companion", compName: "hydra", tarName: "hydra-agent.tar.gz"},
		{name: "legacy actrl companion", compName: "actrl", tarName: "actrls-agent.tar.gz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			agentBin := filepath.Join(binDir, "agent-server")
			compBin := filepath.Join(binDir, tc.compName)

			oldAgent := fakeExecutableScript("agent-old", 0)
			newAgent := fakeExecutableScript("agent-new", 0)
			oldComp := fakeExecutableScript(tc.compName+"-old", 0)
			newComp := fakeExecutableScript(tc.compName+"-new", 0)
			writeFakeBinary(t, agentBin, oldAgent)
			writeFakeBinary(t, compBin, oldComp)

			archiveBytes, archiveSHA := makeTarGz(t, []tarItem{
				{Name: "agent-server", Body: newAgent},
				{Name: tc.compName, Body: newComp},
			})

			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(archiveBytes)
			}))
			defer srv.Close()

			var capturedPlan RestartPlan
			upd := New(Options{
				Role:                 RoleAgent,
				BinaryPath:           agentBin,
				HTTPClient:           srv.Client(),
				AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
				AllowedRedirectHosts: []string{"127.0.0.1"},
				SkipServiceCheck:     true,
				RestartFn: func(ctx context.Context, plan RestartPlan) error {
					capturedPlan = plan
					return nil
				},
			})

			res, err := upd.Apply(context.Background(), ApplyParams{
				Channel:  "dev",
				Version:  "dev-20261214-1234567",
				Commit:   "1234567890abcdef",
				AssetURL: srv.URL + "/releases/download/dev-latest/" + tc.tarName,
				SHA256:   strings.ToUpper(archiveSHA), // uppercase hex must also be accepted
			})
			if err != nil {
				t.Fatalf("Apply agent failed: %v", err)
			}
			if res.Status != "restarting" || res.BackupPath != agentBin+".bak" {
				t.Fatalf("unexpected result: %+v", res)
			}
			if capturedPlan.CompanionPath != compBin || capturedPlan.CompanionBackupPath != compBin+".bak" || !capturedPlan.PreserveDetachedChildren {
				t.Fatalf("unexpected companion paths or PreserveDetachedChildren in plan: %+v", capturedPlan)
			}

			gotAgent, _ := os.ReadFile(agentBin)
			gotAgentBak, _ := os.ReadFile(agentBin + ".bak")
			gotComp, _ := os.ReadFile(compBin)
			gotCompBak, _ := os.ReadFile(compBin + ".bak")
			if !bytes.Equal(gotAgent, newAgent) || !bytes.Equal(gotAgentBak, oldAgent) {
				t.Fatalf("agent-server swap/backup mismatch")
			}
			if !bytes.Equal(gotComp, newComp) || !bytes.Equal(gotCompBak, oldComp) {
				t.Fatalf("%s swap/backup mismatch", tc.compName)
			}
		})
	}
}

func TestUpdaterAllowedHTTPSRedirectAndActrlSmokeFailure(t *testing.T) {
	// 1. Allowed HTTPS redirect succeeds.
	binDir := t.TempDir()
	hubBin := filepath.Join(binDir, "hub")
	writeFakeBinary(t, hubBin, fakeExecutableScript("old-hub", 0))
	newHub := fakeExecutableScript("redirected-new-hub", 0)
	archiveBytes, archiveSHA := makeTarGz(t, []tarItem{{Name: "hub", Body: newHub}})

	redirectSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/v0.2.0/hub.tar.gz":
			http.Redirect(w, r, "/cdn/signed-asset/hub.tar.gz", http.StatusFound)
		case "/cdn/signed-asset/hub.tar.gz":
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer redirectSrv.Close()

	upd := New(Options{
		Role:                 RoleHub,
		BinaryPath:           hubBin,
		HTTPClient:           redirectSrv.Client(),
		AllowedURLPrefixes:   []string{redirectSrv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
	})
	if _, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.2.0",
		AssetURL: redirectSrv.URL + "/releases/download/v0.2.0/hub.tar.gz",
		SHA256:   archiveSHA,
	}); err != nil {
		t.Fatalf("expected allowed HTTPS redirect to succeed, got %v", err)
	}
	got, _ := os.ReadFile(hubBin)
	if !bytes.Equal(got, newHub) {
		t.Fatalf("expected redirected hub binary to be installed")
	}

	// 2. Companion hydra failing smoke test leaves both agent-server and hydra untouched.
	agentDir := t.TempDir()
	agentBin := filepath.Join(agentDir, "agent-server")
	hydraBin := filepath.Join(agentDir, "hydra")
	origAgent := fakeExecutableScript("orig-agent", 0)
	origHydra := fakeExecutableScript("orig-hydra", 0)
	writeFakeBinary(t, agentBin, origAgent)
	writeFakeBinary(t, hydraBin, origHydra)

	badHydraArchive, badHydraSHA := makeTarGz(t, []tarItem{
		{Name: "agent-server", Body: fakeExecutableScript("new-agent-ok", 0)},
		{Name: "hydra", Body: fakeExecutableScript("new-hydra-broken", 1)},
	})
	// Oversized uncompressed entry (gzip bomb simulation) rejected.
	bigEntryBytes := bytes.Repeat([]byte("Z"), 8192)
	bigEntryArchive, bigEntrySHA := makeTarGz(t, []tarItem{
		{Name: "agent-server", Body: bigEntryBytes},
	})

	agentSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/v0.2.0/bad-hydra.tar.gz":
			_, _ = w.Write(badHydraArchive)
		case "/releases/download/v0.2.0/big-entry.tar.gz":
			_, _ = w.Write(bigEntryArchive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer agentSrv.Close()

	agentUpd := New(Options{
		Role:                 RoleAgent,
		BinaryPath:           agentBin,
		HTTPClient:           agentSrv.Client(),
		AllowedURLPrefixes:   []string{agentSrv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
	})
	if _, err := agentUpd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.2.0",
		AssetURL: agentSrv.URL + "/releases/download/v0.2.0/bad-hydra.tar.gz",
		SHA256:   badHydraSHA,
	}); err == nil || !strings.Contains(err.Error(), "smoke test failed for hydra") {
		t.Fatalf("expected hydra smoke test failure, got %v", err)
	}
	if curAgent, _ := os.ReadFile(agentBin); !bytes.Equal(curAgent, origAgent) {
		t.Fatalf("agent-server must remain untouched when hydra smoke test fails")
	}
	if curHydra, _ := os.ReadFile(hydraBin); !bytes.Equal(curHydra, origHydra) {
		t.Fatalf("hydra must remain untouched when hydra smoke test fails")
	}

	agentUpd.maxEntryBytes = 4096
	if _, err := agentUpd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.2.0",
		AssetURL: agentSrv.URL + "/releases/download/v0.2.0/big-entry.tar.gz",
		SHA256:   bigEntrySHA,
	}); err == nil || !strings.Contains(err.Error(), "exceeds limit") {
		t.Fatalf("expected oversized tar entry rejection, got %v", err)
	}
}

func TestUpdaterSecurityRejectionsPreserveExistingBinary(t *testing.T) {
	goodBin := fakeExecutableScript("new-ok", 0)
	badSmokeBin := fakeExecutableScript("new-fail", 1)
	validArchive, validSHA := makeTarGz(t, []tarItem{{Name: "hub", Body: goodBin}})
	wrongSHA := strings.Repeat("a", 64)
	if wrongSHA == validSHA {
		wrongSHA = strings.Repeat("b", 64)
	}

	traversalArchive, traversalSHA := makeTarGz(t, []tarItem{
		{Name: "../escape", Body: goodBin},
	})
	absPathArchive, absPathSHA := makeTarGz(t, []tarItem{
		{Name: "/hub", Body: goodBin},
	})
	symlinkArchive, symlinkSHA := makeTarGz(t, []tarItem{
		{Name: "hub", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
	})
	hardlinkArchive, hardlinkSHA := makeTarGz(t, []tarItem{
		{Name: "hub", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"},
	})
	unknownFileArchive, unknownFileSHA := makeTarGz(t, []tarItem{
		{Name: "hub", Body: goodBin},
		{Name: "evil.sh", Body: goodBin},
	})
	duplicateArchive, duplicateSHA := makeTarGz(t, []tarItem{
		{Name: "hub", Body: goodBin},
		{Name: "hub", Body: goodBin},
	})
	failedSmokeArchive, failedSmokeSHA := makeTarGz(t, []tarItem{
		{Name: "hub", Body: badSmokeBin},
	})
	oversizedPayload := bytes.Repeat([]byte("A"), 4096)
	oversizedSum := sha256.Sum256(oversizedPayload)
	oversizedSHA := hex.EncodeToString(oversizedSum[:])

	var evilTargetHits atomic.Int32
	evilTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilTargetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(validArchive)
	}))
	defer evilTarget.Close()

	plainHTTPTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilTargetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(validArchive)
	}))
	defer plainHTTPTarget.Close()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/v1/good.tar.gz":
			_, _ = w.Write(validArchive)
		case "/releases/download/v1/traversal.tar.gz":
			_, _ = w.Write(traversalArchive)
		case "/releases/download/v1/abspath.tar.gz":
			_, _ = w.Write(absPathArchive)
		case "/releases/download/v1/symlink.tar.gz":
			_, _ = w.Write(symlinkArchive)
		case "/releases/download/v1/hardlink.tar.gz":
			_, _ = w.Write(hardlinkArchive)
		case "/releases/download/v1/unknown.tar.gz":
			_, _ = w.Write(unknownFileArchive)
		case "/releases/download/v1/duplicate.tar.gz":
			_, _ = w.Write(duplicateArchive)
		case "/releases/download/v1/badsmoke.tar.gz":
			_, _ = w.Write(failedSmokeArchive)
		case "/releases/download/v1/oversized.tar.gz":
			_, _ = w.Write(oversizedPayload)
		case "/releases/download/v1/redirect-evil":
			http.Redirect(w, r, evilTarget.URL+"/evil.tar.gz", http.StatusFound)
		case "/releases/download/v1/redirect-http":
			http.Redirect(w, r, plainHTTPTarget.URL+"/plain.tar.gz", http.StatusFound)
		case "/releases/download/v1/redirect-loop":
			http.Redirect(w, r, r.URL.Path, http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cases := []struct {
		name             string
		assetURL         string
		sha256           string
		allowedPrefixes  []string
		allowedRedirects []string
		maxDownload      int64
		wantErrSubstr    string
	}{
		{
			name:          "untrusted URL prefix",
			assetURL:      "https://evil.example.com/releases/download/v1/good.tar.gz",
			sha256:        validSHA,
			wantErrSubstr: "prefix",
		},
		{
			name:          "non-HTTPS URL",
			assetURL:      strings.Replace(srv.URL, "https://", "http://", 1) + "/releases/download/v1/good.tar.gz",
			sha256:        validSHA,
			wantErrSubstr: "https",
		},
		{
			name:          "URL path traversal escape",
			assetURL:      srv.URL + "/releases/download/../../../other/repo/good.tar.gz",
			sha256:        validSHA,
			wantErrSubstr: "traversal",
		},
		{
			name:             "untrusted redirect host",
			assetURL:         srv.URL + "/releases/download/v1/redirect-evil",
			sha256:           validSHA,
			allowedRedirects: []string{"objects.githubusercontent.com"},
			wantErrSubstr:    "allowlist",
		},
		{
			name:             "redirect to non-HTTPS blocked",
			assetURL:         srv.URL + "/releases/download/v1/redirect-http",
			sha256:           validSHA,
			allowedRedirects: []string{"127.0.0.1"},
			wantErrSubstr:    "non-HTTPS",
		},
		{
			name:             "too many redirects blocked",
			assetURL:         srv.URL + "/releases/download/v1/redirect-loop",
			sha256:           validSHA,
			allowedRedirects: []string{"127.0.0.1"},
			wantErrSubstr:    "redirect hops",
		},
		{
			name:          "oversized download rejected",
			assetURL:      srv.URL + "/releases/download/v1/oversized.tar.gz",
			sha256:        oversizedSHA,
			maxDownload:   1024,
			wantErrSubstr: "exceeds maximum",
		},
		{
			name:          "SHA-256 mismatch rejected",
			assetURL:      srv.URL + "/releases/download/v1/good.tar.gz",
			sha256:        wrongSHA,
			wantErrSubstr: "sha256 mismatch",
		},
		{
			name:          "malformed SHA-256 rejected",
			assetURL:      srv.URL + "/releases/download/v1/good.tar.gz",
			sha256:        "not-a-sha",
			wantErrSubstr: "64 hex",
		},
		{
			name:          "tar path traversal rejected",
			assetURL:      srv.URL + "/releases/download/v1/traversal.tar.gz",
			sha256:        traversalSHA,
			wantErrSubstr: "traversal",
		},
		{
			name:          "tar absolute path rejected",
			assetURL:      srv.URL + "/releases/download/v1/abspath.tar.gz",
			sha256:        absPathSHA,
			wantErrSubstr: "absolute",
		},
		{
			name:          "tar symlink rejected",
			assetURL:      srv.URL + "/releases/download/v1/symlink.tar.gz",
			sha256:        symlinkSHA,
			wantErrSubstr: "regular files",
		},
		{
			name:          "tar hardlink rejected",
			assetURL:      srv.URL + "/releases/download/v1/hardlink.tar.gz",
			sha256:        hardlinkSHA,
			wantErrSubstr: "regular files",
		},
		{
			name:          "tar unknown entry rejected",
			assetURL:      srv.URL + "/releases/download/v1/unknown.tar.gz",
			sha256:        unknownFileSHA,
			wantErrSubstr: "allowlist",
		},
		{
			name:          "tar duplicate entry rejected",
			assetURL:      srv.URL + "/releases/download/v1/duplicate.tar.gz",
			sha256:        duplicateSHA,
			wantErrSubstr: "duplicate",
		},
		{
			name:          "failed smoke test rejected",
			assetURL:      srv.URL + "/releases/download/v1/badsmoke.tar.gz",
			sha256:        failedSmokeSHA,
			wantErrSubstr: "smoke test",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			hubBin := filepath.Join(binDir, "hub")
			origBytes := fakeExecutableScript("hub-original-"+tc.name, 0)
			writeFakeBinary(t, hubBin, origBytes)

			prefixes := tc.allowedPrefixes
			if len(prefixes) == 0 {
				prefixes = []string{srv.URL + "/releases/download/"}
			}
			redirects := tc.allowedRedirects
			if len(redirects) == 0 {
				redirects = []string{"127.0.0.1"}
			}
			restartCalled := false
			upd := New(Options{
				Role:                 RoleHub,
				BinaryPath:           hubBin,
				HTTPClient:           srv.Client(),
				AllowedURLPrefixes:   prefixes,
				AllowedRedirectHosts: redirects,
				SkipServiceCheck:     true,
				RestartFn: func(ctx context.Context, plan RestartPlan) error {
					restartCalled = true
					return nil
				},
			})
			if tc.maxDownload > 0 {
				upd.maxDownloadBytes = tc.maxDownload
			}

			_, err := upd.Apply(context.Background(), ApplyParams{
				Channel:  "release",
				Version:  "v1.0.0",
				AssetURL: tc.assetURL,
				SHA256:   tc.sha256,
			})
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErrSubstr)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErrSubstr)) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErrSubstr)
			}
			if restartCalled {
				t.Fatalf("RestartFn must not be called on failed update")
			}
			gotBytes, readErr := os.ReadFile(hubBin)
			if readErr != nil || !bytes.Equal(gotBytes, origBytes) {
				t.Fatalf("existing binary was modified on failure! err=%v", readErr)
			}
			entries, _ := os.ReadDir(binDir)
			if len(entries) != 1 || entries[0].Name() != "hub" {
				names := make([]string, 0, len(entries))
				for _, e := range entries {
					names = append(names, e.Name())
				}
				t.Fatalf("temp files leaked in binDir: %v", names)
			}
		})
	}

	if hits := evilTargetHits.Load(); hits != 0 {
		t.Fatalf("blocked redirect targets must never be contacted, got %d hits", hits)
	}
}

func TestUpdaterConcurrentApplyReturnsErrInProgress(t *testing.T) {
	binDir := t.TempDir()
	hubBin := filepath.Join(binDir, "hub")
	writeFakeBinary(t, hubBin, fakeExecutableScript("old", 0))

	archiveBytes, archiveSHA := makeTarGz(t, []tarItem{
		{Name: "hub", Body: fakeExecutableScript("new", 0)},
	})

	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		_, _ = w.Write(archiveBytes)
	}))
	defer srv.Close()

	upd := New(Options{
		Role:                 RoleHub,
		BinaryPath:           hubBin,
		HTTPClient:           srv.Client(),
		AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
	})

	params := ApplyParams{
		Channel:  "release",
		Version:  "v0.2.0",
		AssetURL: srv.URL + "/releases/download/v0.2.0/hub.tar.gz",
		SHA256:   archiveSHA,
	}

	var wg sync.WaitGroup
	var firstErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, firstErr = upd.Apply(context.Background(), params)
	}()

	<-started
	_, secondErr := upd.Apply(context.Background(), params)
	close(release)
	wg.Wait()

	if firstErr != nil {
		t.Fatalf("first Apply failed: %v", firstErr)
	}
	if !errors.Is(secondErr, ErrInProgress) {
		t.Fatalf("expected ErrInProgress for concurrent Apply, got %v", secondErr)
	}
}

func TestUpdaterRestartFailureRestoresBackupImmediately(t *testing.T) {
	binDir := t.TempDir()
	agentBin := filepath.Join(binDir, "agent-server")
	actrlBin := filepath.Join(binDir, "actrl")
	origAgent := fakeExecutableScript("agent-orig", 0)
	origActrl := fakeExecutableScript("actrl-orig", 0)
	writeFakeBinary(t, agentBin, origAgent)
	writeFakeBinary(t, actrlBin, origActrl)

	archiveBytes, archiveSHA := makeTarGz(t, []tarItem{
		{Name: "agent-server", Body: fakeExecutableScript("agent-new", 0)},
		{Name: "actrl", Body: fakeExecutableScript("actrl-new", 0)},
	})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archiveBytes)
	}))
	defer srv.Close()

	upd := New(Options{
		Role:                 RoleAgent,
		BinaryPath:           agentBin,
		HTTPClient:           srv.Client(),
		AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		RestartFn: func(ctx context.Context, plan RestartPlan) error {
			return errors.New("launchctl unavailable")
		},
	})

	_, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.2.0",
		AssetURL: srv.URL + "/releases/download/v0.2.0/agent.tar.gz",
		SHA256:   archiveSHA,
	})
	if err == nil || !strings.Contains(err.Error(), "launchctl unavailable") {
		t.Fatalf("expected restart error, got %v", err)
	}

	gotAgent, _ := os.ReadFile(agentBin)
	gotActrl, _ := os.ReadFile(actrlBin)
	if !bytes.Equal(gotAgent, origAgent) {
		t.Fatalf("expected agent-server restored to original bytes on restart failure")
	}
	if !bytes.Equal(gotActrl, origActrl) {
		t.Fatalf("expected actrl restored to original bytes on restart failure")
	}
}

func TestUpdaterNonServiceEnvironmentReturnsErrNotSupported(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	binDir := t.TempDir()
	agentBin := filepath.Join(binDir, "agent-server")
	hubBin := filepath.Join(binDir, "hub")
	writeFakeBinary(t, agentBin, fakeExecutableScript("agent", 0))
	writeFakeBinary(t, hubBin, fakeExecutableScript("hub", 0))

	agentUpd := New(Options{
		Role:             RoleAgent,
		BinaryPath:       agentBin,
		ServiceLabel:     "com.hydra.test.missing.agent",
		ServiceName:      "hydra-test-missing-agent",
		SkipServiceCheck: false,
	})
	ok, reason := agentUpd.Eligible()
	if ok {
		t.Fatalf("expected non-service agent to be ineligible")
	}
	if !strings.Contains(reason, "scripts/install-agent-service.sh") {
		t.Fatalf("expected actionable install-agent-service.sh hint, got %q", reason)
	}
	_, err := agentUpd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.2.0",
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent.tar.gz",
		SHA256:   strings.Repeat("a", 64),
	})
	if !errors.Is(err, ErrNotSupported) {
		t.Fatalf("expected ErrNotSupported, got %v", err)
	}

	hubUpd := New(Options{
		Role:             RoleHub,
		BinaryPath:       hubBin,
		ServiceLabel:     "com.hydra.test.missing.hub",
		ServiceName:      "hydra-test-missing-hub",
		SkipServiceCheck: false,
	})
	ok, reason = hubUpd.Eligible()
	if ok || !strings.Contains(reason, "scripts/install-hub-service.sh") {
		t.Fatalf("expected ineligible hub with scripts/install-hub-service.sh hint, got ok=%v reason=%q", ok, reason)
	}

	// go-build temp binary must be rejected even with SkipServiceCheck=true.
	goBuildDir := filepath.Join(t.TempDir(), "go-build123456", "b001", "exe")
	if err := os.MkdirAll(goBuildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	goBuildBin := filepath.Join(goBuildDir, "agent-server")
	writeFakeBinary(t, goBuildBin, fakeExecutableScript("go-run", 0))
	goRunUpd := New(Options{
		Role:             RoleAgent,
		BinaryPath:       goBuildBin,
		SkipServiceCheck: true,
	})
	if ok, reason := goRunUpd.Eligible(); ok || !strings.Contains(reason, "go-build") {
		t.Fatalf("expected go-build binary rejected, got ok=%v reason=%q", ok, reason)
	}
}

func TestUpdaterDefaultServiceFallsBackToLegacyInstalledService(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("OS service checks only apply on darwin/linux")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)

	binDir := t.TempDir()
	agentBin := filepath.Join(binDir, "agent-server")
	writeFakeBinary(t, agentBin, fakeExecutableScript("agent", 0))

	// Create ONLY the legacy ACtrls service definition in the isolated HOME.
	if runtime.GOOS == "darwin" {
		laDir := filepath.Join(home, "Library", "LaunchAgents")
		if err := os.MkdirAll(laDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(laDir, legacyAgentLabel+".plist"), []byte("<plist/>"), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		unitDir := filepath.Join(home, ".config", "systemd", "user")
		if err := os.MkdirAll(unitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(unitDir, legacyAgentService+".service"), []byte("[Unit]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	upd := New(Options{
		Role:             RoleAgent,
		BinaryPath:       agentBin,
		SkipServiceCheck: false,
	})
	ok, reason := upd.Eligible()
	if !ok {
		t.Fatalf("expected default updater to detect legacy installed service, got ineligible: %q", reason)
	}
	label, svc, resolvedOK, _ := upd.resolveInstalledService()
	if !resolvedOK {
		t.Fatalf("expected resolveInstalledService ok=true")
	}
	if runtime.GOOS == "darwin" && label != legacyAgentLabel {
		t.Fatalf("resolved darwin label = %q, want %q", label, legacyAgentLabel)
	}
	if runtime.GOOS == "linux" && svc != legacyAgentService {
		t.Fatalf("resolved linux service = %q, want %q", svc, legacyAgentService)
	}

	// Primary Hydra service takes precedence once installed.
	if runtime.GOOS == "darwin" {
		if err := os.WriteFile(filepath.Join(home, "Library", "LaunchAgents", DefaultAgentLabel+".plist"), []byte("<plist/>"), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(filepath.Join(home, ".config", "systemd", "user", DefaultAgentService+".service"), []byte("[Unit]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	label, svc, resolvedOK, _ = upd.resolveInstalledService()
	if !resolvedOK {
		t.Fatalf("expected resolveInstalledService ok=true after hydra service install")
	}
	if runtime.GOOS == "darwin" && label != DefaultAgentLabel {
		t.Fatalf("resolved darwin label = %q, want %q", label, DefaultAgentLabel)
	}
	if runtime.GOOS == "linux" && svc != DefaultAgentService {
		t.Fatalf("resolved linux service = %q, want %q", svc, DefaultAgentService)
	}
}

func TestSSRFBlockedIPsAndDialContext(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"127.0.1.1",
		"::1",
		"::ffff:127.0.0.1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"fe80::1",
		"fc00::1",
		"0.0.0.0",
		"::",
		"100.64.0.1",
		"240.0.0.1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("failed to parse IP %q", s)
		}
		if !isBlockedIP(ip) {
			t.Fatalf("expected IP %q to be blocked", s)
		}
	}

	allowed := []string{
		"140.82.121.4",
		"185.199.108.133",
		"2606:50c0:8000::154",
	}
	for _, s := range allowed {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("failed to parse IP %q", s)
		}
		if isBlockedIP(ip) {
			t.Fatalf("expected public IP %q to be allowed", s)
		}
	}

	if _, err := safePublicDialContext(context.Background(), "tcp", "127.0.0.1:443"); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("expected safePublicDialContext to reject 127.0.0.1, got %v", err)
	}
}

func TestGeneratedRollbackScriptsRestoreBackupOnHealthFailure(t *testing.T) {
	t.Run("darwin launchd rollback restores main and companion binaries", func(t *testing.T) {
		dir := t.TempDir()
		binPath := filepath.Join(dir, "agent-server")
		bakPath := binPath + ".bak"
		compPath := filepath.Join(dir, "actrl")
		compBakPath := compPath + ".bak"
		logPath := filepath.Join(dir, "self-update.log")
		helperPath := filepath.Join(dir, "restart.sh")
		restartPlistPath := filepath.Join(dir, "restart.plist")
		stateFile := filepath.Join(dir, "kickstart.count")

		writeFakeBinary(t, binPath, []byte("BROKEN_NEW_AGENT"))
		writeFakeBinary(t, bakPath, []byte("GOOD_OLD_AGENT"))
		writeFakeBinary(t, compPath, []byte("BROKEN_NEW_ACTRL"))
		writeFakeBinary(t, compBakPath, []byte("GOOD_OLD_ACTRL"))

		// Mock launchctl: first kickstart fails health check (not running);
		// second kickstart (after rollback) reports state = running with current shell's parent PID ($$ is alive!).
		mockLaunchctl := filepath.Join(dir, "mock-launchctl")
		mockScript := fmt.Sprintf(`#!/usr/bin/env bash
STATE=%s
BIN=%s
case "$1" in
  kickstart)
    c=0
    [[ -f "$STATE" ]] && c=$(cat "$STATE")
    c=$((c + 1))
    echo "$c" > "$STATE"
    exit 0
    ;;
  print)
    if [[ ! -f "$STATE" ]]; then
      echo "state = running"
      echo "    pid = $$"
      exit 0
    fi
    if grep -q "GOOD_OLD_AGENT" "$BIN"; then
      echo "state = running"
      echo "    pid = %d"
      exit 0
    fi
    echo "state = not running"
    exit 0
    ;;
  bootout|bootstrap)
    exit 0
    ;;
esac
exit 0
`, shellQuote(stateFile), shellQuote(binPath), os.Getpid())
		writeFakeBinary(t, mockLaunchctl, []byte(mockScript))

		plan := RestartPlan{
			Role:                RoleAgent,
			BinaryPath:          binPath,
			BackupPath:          bakPath,
			CompanionPath:       compPath,
			CompanionBackupPath: compBakPath,
			ServiceLabel:        "com.actrls.agent.test",
			ServiceName:         "actrls-agent-test",
			Delay:               0,
			LogPath:             logPath,
		}
		hooks := scriptHooks{
			launchctlBin:     mockLaunchctl,
			curlBin:          "curl",
			awkBin:           "awk",
			checkIntervalSec: 0,
			uid:              os.Getuid(),
		}
		script := renderDarwinRestartScript(plan, "com.actrls.agent.test.restart", filepath.Join(dir, "main.plist"), restartPlistPath, helperPath, hooks)
		if err := os.WriteFile(helperPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}

		// Validate plist syntax on macOS.
		plistContent := renderDarwinRestartPlist("com.actrls.agent.test.restart", helperPath, logPath)
		if err := os.WriteFile(restartPlistPath, []byte(plistContent), 0o600); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "darwin" {
			if out, err := exec.Command("plutil", "-lint", restartPlistPath).CombinedOutput(); err != nil {
				t.Fatalf("plutil -lint failed: %v (%s)", err, string(out))
			}
		}

		out, err := exec.Command("/bin/bash", helperPath).CombinedOutput()
		if err != nil {
			logData, _ := os.ReadFile(logPath)
			t.Fatalf("darwin helper script failed: %v\nout=%s\nlog=%s", err, string(out), string(logData))
		}

		gotBin, _ := os.ReadFile(binPath)
		gotComp, _ := os.ReadFile(compPath)
		if string(gotBin) != "GOOD_OLD_AGENT" {
			t.Fatalf("expected binary rolled back to GOOD_OLD_AGENT, got %q", string(gotBin))
		}
		if string(gotComp) != "GOOD_OLD_ACTRL" {
			t.Fatalf("expected companion rolled back to GOOD_OLD_ACTRL, got %q", string(gotComp))
		}
		logData, _ := os.ReadFile(logPath)
		if !strings.Contains(string(logData), "ROLLBACK SUCCEEDED") {
			t.Fatalf("expected ROLLBACK SUCCEEDED in log, got:\n%s", string(logData))
		}
	})

	t.Run("linux systemd hub rollback triggers on health_url failure", func(t *testing.T) {
		dir := t.TempDir()
		binPath := filepath.Join(dir, "hub")
		bakPath := binPath + ".bak"
		logPath := filepath.Join(dir, "self-update.log")
		helperPath := filepath.Join(dir, "restart.sh")

		writeFakeBinary(t, binPath, []byte("BROKEN_HUB"))
		writeFakeBinary(t, bakPath, []byte("HEALTHY_HUB"))

		// Mock systemctl: always reports active with stable PID 4242.
		mockSystemctl := filepath.Join(dir, "mock-systemctl")
		writeFakeBinary(t, mockSystemctl, []byte(`#!/usr/bin/env bash
for arg in "$@"; do
  case "$arg" in
    is-active) exit 0 ;;
    show) echo "4242"; exit 0 ;;
  esac
done
exit 0
`))

		// Mock curl: fails when BROKEN_HUB is installed, succeeds after HEALTHY_HUB is restored.
		mockCurl := filepath.Join(dir, "mock-curl")
		writeFakeBinary(t, mockCurl, []byte(fmt.Sprintf(`#!/usr/bin/env bash
grep -q "HEALTHY_HUB" %s
`, shellQuote(binPath))))

		plan := RestartPlan{
			Role:         RoleHub,
			BinaryPath:   binPath,
			BackupPath:   bakPath,
			ServiceLabel: "com.actrls.hub.test",
			ServiceName:  "actrls-hub-test",
			HealthURL:    "http://127.0.0.1:8080/healthz",
			Delay:        0,
			LogPath:      logPath,
		}
		hooks := scriptHooks{
			systemctlBin:     mockSystemctl,
			curlBin:          mockCurl,
			checkIntervalSec: 0,
		}
		script := renderLinuxRestartScript(plan, helperPath, hooks)
		if err := os.WriteFile(helperPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}

		out, err := exec.Command("/bin/bash", helperPath, "0").CombinedOutput()
		if err != nil {
			logData, _ := os.ReadFile(logPath)
			t.Fatalf("linux helper script failed: %v\nout=%s\nlog=%s", err, string(out), string(logData))
		}

		gotBin, _ := os.ReadFile(binPath)
		if string(gotBin) != "HEALTHY_HUB" {
			t.Fatalf("expected hub binary rolled back to HEALTHY_HUB, got %q", string(gotBin))
		}
		logData, _ := os.ReadFile(logPath)
		if !strings.Contains(string(logData), "ROLLBACK SUCCEEDED") {
			t.Fatalf("expected ROLLBACK SUCCEEDED in log, got:\n%s", string(logData))
		}
	})
}

func makeLargeTestArchive(t *testing.T, marker string) ([]byte, []byte, string) {
	t.Helper()
	// Include deterministic high-entropy comment lines so the gzip archive is multi-kilobyte
	// and splits cleanly across Range chunks.
	var buf bytes.Buffer
	buf.Write(fakeExecutableScript(marker, 0))
	seed := sha256.Sum256([]byte(marker))
	for i := 0; i < 64; i++ {
		seed = sha256.Sum256(seed[:])
		buf.WriteString("# ")
		buf.WriteString(hex.EncodeToString(seed[:]))
		buf.WriteByte('\n')
	}
	script := buf.Bytes()
	archive, sha := makeTarGz(t, []tarItem{
		{Name: "hub", Body: script},
	})
	if len(archive) < 1024 {
		t.Fatalf("expected archive >= 1024 bytes, got %d", len(archive))
	}
	return script, archive, sha
}

func TestUpdaterRangeResume206AfterDisconnect(t *testing.T) {
	binDir := t.TempDir()
	hubBin := filepath.Join(binDir, "hub")
	writeFakeBinary(t, hubBin, fakeExecutableScript("old-hub", 0))

	newBin, archiveBytes, archiveSHA := makeLargeTestArchive(t, "resumed-hub")
	splitAt := len(archiveBytes) / 2
	const etag = `"actrls-test-etag-v1"`

	var attempts atomic.Int32
	var gotRangeHeader atomic.Value
	var gotIfRangeHeader atomic.Value

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(archiveBytes[:splitAt])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			panic(http.ErrAbortHandler)
		}

		gotRangeHeader.Store(r.Header.Get("Range"))
		gotIfRangeHeader.Store(r.Header.Get("If-Range"))
		wantRange := fmt.Sprintf("bytes=%d-", splitAt)
		if r.Header.Get("Range") != wantRange {
			http.Error(w, "unexpected range: "+r.Header.Get("Range"), http.StatusBadRequest)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", splitAt, len(archiveBytes)-1, len(archiveBytes)))
		w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)-splitAt))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(archiveBytes[splitAt:])
	}))
	defer srv.Close()

	upd := New(Options{
		Role:                 RoleHub,
		BinaryPath:           hubBin,
		HTTPClient:           srv.Client(),
		AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		RetryBackoff:         5 * time.Millisecond,
		RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
	})

	if _, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.3.0",
		AssetURL: srv.URL + "/releases/download/v0.3.0/hub.tar.gz",
		SHA256:   archiveSHA,
	}); err != nil {
		t.Fatalf("Apply with Range resume failed: %v", err)
	}

	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts.Load())
	}
	if gotRangeHeader.Load() != fmt.Sprintf("bytes=%d-", splitAt) {
		t.Fatalf("unexpected Range header: %v", gotRangeHeader.Load())
	}
	if gotIfRangeHeader.Load() != etag {
		t.Fatalf("expected If-Range=%q, got %v", etag, gotIfRangeHeader.Load())
	}
	got, _ := os.ReadFile(hubBin)
	if !bytes.Equal(got, newBin) {
		t.Fatalf("expected resumed hub binary installed")
	}
}

func TestUpdaterStallDetectionTriggersRangeResume(t *testing.T) {
	binDir := t.TempDir()
	hubBin := filepath.Join(binDir, "hub")
	writeFakeBinary(t, hubBin, fakeExecutableScript("old-hub", 0))

	newBin, archiveBytes, archiveSHA := makeLargeTestArchive(t, "stall-recovered-hub")
	splitAt := len(archiveBytes) / 3

	var attempts atomic.Int32
	stallCancelled := make(chan struct{})

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
			w.Header().Set("Last-Modified", "Mon, 14 Dec 2026 00:00:00 GMT")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(archiveBytes[:splitAt])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// Stall until the client cancels this attempt via ReadStallTimeout.
			<-r.Context().Done()
			close(stallCancelled)
			return
		}

		wantRange := fmt.Sprintf("bytes=%d-", splitAt)
		if r.Header.Get("Range") != wantRange {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		if r.Header.Get("If-Range") != "Mon, 14 Dec 2026 00:00:00 GMT" {
			http.Error(w, "missing If-Range Last-Modified", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", splitAt, len(archiveBytes)-1, len(archiveBytes)))
		w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)-splitAt))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(archiveBytes[splitAt:])
	}))
	defer srv.Close()

	upd := New(Options{
		Role:                 RoleHub,
		BinaryPath:           hubBin,
		HTTPClient:           srv.Client(),
		AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		ReadStallTimeout:     120 * time.Millisecond,
		RetryBackoff:         5 * time.Millisecond,
		RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
	})

	start := time.Now()
	if _, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.3.0",
		AssetURL: srv.URL + "/releases/download/v0.3.0/hub.tar.gz",
		SHA256:   archiveSHA,
	}); err != nil {
		t.Fatalf("Apply after stall failed: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 5*time.Second {
		t.Fatalf("expected prompt stall recovery, took %v", elapsed)
	}

	select {
	case <-stallCancelled:
	case <-time.After(time.Second):
		t.Fatalf("expected stalled server handler context to be cancelled")
	}

	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts.Load())
	}
	got, _ := os.ReadFile(hubBin)
	if !bytes.Equal(got, newBin) {
		t.Fatalf("expected stall-recovered hub binary installed")
	}
}

func TestUpdaterServerIgnoresRangeAndReturns200TruncatesCleanly(t *testing.T) {
	binDir := t.TempDir()
	hubBin := filepath.Join(binDir, "hub")
	writeFakeBinary(t, hubBin, fakeExecutableScript("old-hub", 0))

	newBin, archiveBytes, archiveSHA := makeLargeTestArchive(t, "reset-200-hub")
	splitAt := len(archiveBytes) / 2

	var attempts atomic.Int32
	var sawRangeOnAttempt2 atomic.Bool

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(archiveBytes[:splitAt])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			panic(http.ErrAbortHandler)
		}
		if r.Header.Get("Range") != "" {
			sawRangeOnAttempt2.Store(true)
		}
		// Ignore Range and return full 200 OK body.
		w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(archiveBytes)
	}))
	defer srv.Close()

	upd := New(Options{
		Role:                 RoleHub,
		BinaryPath:           hubBin,
		HTTPClient:           srv.Client(),
		AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		RetryBackoff:         5 * time.Millisecond,
		RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
	})

	if _, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.3.0",
		AssetURL: srv.URL + "/releases/download/v0.3.0/hub.tar.gz",
		SHA256:   archiveSHA,
	}); err != nil {
		t.Fatalf("Apply after 200 reset failed: %v", err)
	}
	if !sawRangeOnAttempt2.Load() {
		t.Fatalf("expected Range header on attempt 2")
	}
	got, _ := os.ReadFile(hubBin)
	if !bytes.Equal(got, newBin) {
		t.Fatalf("expected 200-reset hub binary installed without doubled bytes")
	}
}

func TestUpdaterCorruptedResumedChunkFailsFullSHA256AndCleansTempFile(t *testing.T) {
	binDir := t.TempDir()
	hubBin := filepath.Join(binDir, "hub")
	origBin := fakeExecutableScript("old-hub", 0)
	writeFakeBinary(t, hubBin, origBin)

	_, archiveBytes, archiveSHA := makeLargeTestArchive(t, "corrupted-resume-hub")
	splitAt := len(archiveBytes) / 2

	corruptedTail := append([]byte(nil), archiveBytes[splitAt:]...)
	corruptedTail[len(corruptedTail)/2] ^= 0xFF

	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(archiveBytes[:splitAt])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", splitAt, len(archiveBytes)-1, len(archiveBytes)))
		w.Header().Set("Content-Length", strconv.Itoa(len(corruptedTail)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(corruptedTail)
	}))
	defer srv.Close()

	upd := New(Options{
		Role:                 RoleHub,
		BinaryPath:           hubBin,
		HTTPClient:           srv.Client(),
		AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		RetryBackoff:         5 * time.Millisecond,
		RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
	})

	_, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.3.0",
		AssetURL: srv.URL + "/releases/download/v0.3.0/hub.tar.gz",
		SHA256:   archiveSHA,
	})
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}

	got, _ := os.ReadFile(hubBin)
	if !bytes.Equal(got, origBin) {
		t.Fatalf("existing binary must remain untouched on SHA-256 mismatch")
	}
	entries, _ := os.ReadDir(binDir)
	if len(entries) != 1 || entries[0].Name() != "hub" {
		t.Fatalf("expected temp archive cleaned up, remaining entries: %d", len(entries))
	}
}

func TestUpdater416ResetAndPermanent404NoRetry(t *testing.T) {
	t.Run("416 resets to offset 0 and succeeds", func(t *testing.T) {
		binDir := t.TempDir()
		hubBin := filepath.Join(binDir, "hub")
		writeFakeBinary(t, hubBin, fakeExecutableScript("old-hub", 0))

		newBin, archiveBytes, archiveSHA := makeLargeTestArchive(t, "416-recovered-hub")
		splitAt := len(archiveBytes) / 2

		var attempts atomic.Int32
		var thirdAttemptRange atomic.Value

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch attempts.Add(1) {
			case 1:
				w.Header().Set("ETag", `"etag-1"`)
				w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(archiveBytes[:splitAt])
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				panic(http.ErrAbortHandler)
			case 2:
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			default:
				thirdAttemptRange.Store(r.Header.Get("Range"))
				w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(archiveBytes)
			}
		}))
		defer srv.Close()

		upd := New(Options{
			Role:                 RoleHub,
			BinaryPath:           hubBin,
			HTTPClient:           srv.Client(),
			AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
			AllowedRedirectHosts: []string{"127.0.0.1"},
			SkipServiceCheck:     true,
			RetryBackoff:         5 * time.Millisecond,
			RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
		})

		if _, err := upd.Apply(context.Background(), ApplyParams{
			Channel:  "release",
			Version:  "v0.3.0",
			AssetURL: srv.URL + "/releases/download/v0.3.0/hub.tar.gz",
			SHA256:   archiveSHA,
		}); err != nil {
			t.Fatalf("Apply after 416 reset failed: %v", err)
		}
		if attempts.Load() != 3 {
			t.Fatalf("expected 3 attempts, got %d", attempts.Load())
		}
		if thirdAttemptRange.Load() != "" {
			t.Fatalf("expected Range cleared after 416 reset, got %q", thirdAttemptRange.Load())
		}
		got, _ := os.ReadFile(hubBin)
		if !bytes.Equal(got, newBin) {
			t.Fatalf("expected binary installed after 416 recovery")
		}
	})

	t.Run("non-contiguous 206 resets to offset 0 and succeeds", func(t *testing.T) {
		binDir := t.TempDir()
		hubBin := filepath.Join(binDir, "hub")
		writeFakeBinary(t, hubBin, fakeExecutableScript("old-hub", 0))

		newBin, archiveBytes, archiveSHA := makeLargeTestArchive(t, "bad206-recovered-hub")
		splitAt := len(archiveBytes) / 2

		var attempts atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch attempts.Add(1) {
			case 1:
				w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(archiveBytes[:splitAt])
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				panic(http.ErrAbortHandler)
			case 2:
				// Return wrong start offset (0 instead of splitAt).
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(archiveBytes)-1, len(archiveBytes)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(archiveBytes)
			default:
				w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(archiveBytes)
			}
		}))
		defer srv.Close()

		upd := New(Options{
			Role:                 RoleHub,
			BinaryPath:           hubBin,
			HTTPClient:           srv.Client(),
			AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
			AllowedRedirectHosts: []string{"127.0.0.1"},
			SkipServiceCheck:     true,
			RetryBackoff:         5 * time.Millisecond,
			RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
		})

		if _, err := upd.Apply(context.Background(), ApplyParams{
			Channel:  "release",
			Version:  "v0.3.0",
			AssetURL: srv.URL + "/releases/download/v0.3.0/hub.tar.gz",
			SHA256:   archiveSHA,
		}); err != nil {
			t.Fatalf("Apply after non-contiguous 206 failed: %v", err)
		}
		got, _ := os.ReadFile(hubBin)
		if !bytes.Equal(got, newBin) {
			t.Fatalf("expected binary installed cleanly")
		}
	})

	t.Run("permanent 404 fails immediately without retrying", func(t *testing.T) {
		binDir := t.TempDir()
		hubBin := filepath.Join(binDir, "hub")
		writeFakeBinary(t, hubBin, fakeExecutableScript("old-hub", 0))

		_, _, archiveSHA := makeLargeTestArchive(t, "not-found-hub")
		var attempts atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			http.NotFound(w, r)
		}))
		defer srv.Close()

		upd := New(Options{
			Role:                 RoleHub,
			BinaryPath:           hubBin,
			HTTPClient:           srv.Client(),
			AllowedURLPrefixes:   []string{srv.URL + "/releases/download/"},
			AllowedRedirectHosts: []string{"127.0.0.1"},
			SkipServiceCheck:     true,
			RetryBackoff:         5 * time.Millisecond,
			RestartFn:            func(ctx context.Context, plan RestartPlan) error { return nil },
		})

		_, err := upd.Apply(context.Background(), ApplyParams{
			Channel:  "release",
			Version:  "v0.3.0",
			AssetURL: srv.URL + "/releases/download/v0.3.0/hub.tar.gz",
			SHA256:   archiveSHA,
		})
		if err == nil || !strings.Contains(err.Error(), "404") {
			t.Fatalf("expected 404 error, got %v", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("expected 404 to fail immediately in 1 attempt, got %d", attempts.Load())
		}
	})
}

func TestUpdaterProxyModeSucceedsWhileDirectModeBlocksLoopback(t *testing.T) {
	binDir := t.TempDir()
	hubBin := filepath.Join(binDir, "hub")
	writeFakeBinary(t, hubBin, fakeExecutableScript("old-hub", 0))

	newBin, archiveBytes, archiveSHA := makeLargeTestArchive(t, "proxied-hub")

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/releases/download/v0.3.0/hub.tar.gz" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(archiveBytes)
	}))
	defer originSrv.Close()

	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		// Forward HTTP proxy request to originSrv.
		outReq, err := http.NewRequestWithContext(r.Context(), r.Method, r.RequestURI, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp, err := originSrv.Client().Do(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer proxySrv.Close()

	assetURL := originSrv.URL + "/releases/download/v0.3.0/hub.tar.gz"

	// Note: HTTPClient is nil so Updater builds the real NewHTTPTransport.
	upd := New(Options{
		Role:                 RoleHub,
		BinaryPath:           hubBin,
		AllowedURLPrefixes:   []string{originSrv.URL + "/releases/download/"},
		AllowedRedirectHosts: []string{"127.0.0.1"},
		SkipServiceCheck:     true,
		RetryBackoff:         5 * time.Millisecond,
		NetworkConfig: NetworkConfig{
			Mode:     NetworkModeProxy,
			ProxyURL: proxySrv.URL,
		},
		RestartFn: func(ctx context.Context, plan RestartPlan) error { return nil },
	})

	if _, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.3.0",
		AssetURL: assetURL,
		SHA256:   archiveSHA,
	}); err != nil {
		t.Fatalf("Apply via local proxy failed: %v", err)
	}
	if proxyHits.Load() != 1 {
		t.Fatalf("expected request routed through local proxy once, got %d hits", proxyHits.Load())
	}
	got, _ := os.ReadFile(hubBin)
	if !bytes.Equal(got, newBin) {
		t.Fatalf("expected proxied hub binary installed")
	}

	// Switch to direct mode on the same Updater: loopback MUST still be blocked by SafePublicDialContext.
	if err := upd.SetNetworkConfig(NetworkConfig{Mode: NetworkModeDirect}); err != nil {
		t.Fatalf("SetNetworkConfig direct failed: %v", err)
	}
	_, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.3.0",
		AssetURL: assetURL,
		SHA256:   archiveSHA,
	})
	if err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("expected direct mode to block loopback IP via SafePublicDialContext, got %v", err)
	}
}

func TestUpdaterMirrorModeRewritesAndVerifiesIntegrity(t *testing.T) {
	newBin, archiveBytes, archiveSHA := makeLargeTestArchive(t, "mirrored-hub")
	tamperedArchive := append([]byte(nil), archiveBytes...)
	tamperedArchive[len(tamperedArchive)/2] ^= 0xFF

	officialURL := "https://github.com/66Ronghua99/Hydra/releases/download/v0.3.0/hub.tar.gz"
	tamperedURL := "https://github.com/66Ronghua99/Hydra/releases/download/v0.3.0/hub-tampered.tar.gz"

	var sawPath atomic.Value
	mirrorSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawPath.Store(r.URL.Path)
		switch r.URL.Path {
		case "/" + officialURL:
			w.Header().Set("Content-Length", strconv.Itoa(len(archiveBytes)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(archiveBytes)
		case "/" + tamperedURL:
			w.Header().Set("Content-Length", strconv.Itoa(len(tamperedArchive)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tamperedArchive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mirrorSrv.Close()

	// Route "example.com:443" (included in httptest TLS cert SANs) to mirrorSrv so
	// allowInsecureTestHTTP remains false and official HTTPS validation stays active.
	mirrorClient := mirrorSrv.Client()
	baseTransport := mirrorClient.Transport.(*http.Transport).Clone()
	baseTransport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, mirrorSrv.Listener.Addr().String())
	}
	mirrorClient.Transport = baseTransport

	binDir := t.TempDir()
	hubBin := filepath.Join(binDir, "hub")
	origBin := fakeExecutableScript("old-hub", 0)
	writeFakeBinary(t, hubBin, origBin)

	upd := New(Options{
		Role:             RoleHub,
		BinaryPath:       hubBin,
		HTTPClient:       mirrorClient,
		SkipServiceCheck: true,
		RetryBackoff:     5 * time.Millisecond,
		NetworkConfig: NetworkConfig{
			Mode:      NetworkModeMirror,
			MirrorURL: "https://example.com/",
		},
		RestartFn: func(ctx context.Context, plan RestartPlan) error { return nil },
	})

	// 1. Valid mirrored download succeeds.
	if _, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.3.0",
		AssetURL: officialURL,
		SHA256:   archiveSHA,
	}); err != nil {
		t.Fatalf("Apply via mirror failed: %v", err)
	}
	if sawPath.Load() != "/"+officialURL {
		t.Fatalf("expected mirror path %q, got %v", "/"+officialURL, sawPath.Load())
	}
	got, _ := os.ReadFile(hubBin)
	if !bytes.Equal(got, newBin) {
		t.Fatalf("expected mirrored binary installed")
	}

	// 2. Mirror returning tampered bytes fails full-file SHA-256 verification and preserves binary.
	writeFakeBinary(t, hubBin, origBin)
	_, err := upd.Apply(context.Background(), ApplyParams{
		Channel:  "release",
		Version:  "v0.3.0",
		AssetURL: tamperedURL,
		SHA256:   archiveSHA,
	})
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch on tampered mirror bytes, got %v", err)
	}
	gotAfterTamper, _ := os.ReadFile(hubBin)
	if !bytes.Equal(gotAfterTamper, origBin) {
		t.Fatalf("existing binary must be preserved when mirror returns tampered bytes")
	}

	// 3. Malicious mirror configurations are rejected by SetNetworkConfig.
	badMirrors := []string{
		"http://example.com",
		"https://user:pass@example.com",
		"https://example.com/a/../b",
		"https://127.0.0.1:8443",
		"https://10.0.0.1",
		"https://[::1]",
	}
	for _, bad := range badMirrors {
		if err := upd.SetNetworkConfig(NetworkConfig{
			Mode:      NetworkModeMirror,
			MirrorURL: bad,
		}); err == nil {
			t.Fatalf("expected SetNetworkConfig to reject malicious mirror %q", bad)
		}
	}
}

func TestUpdaterSetNetworkConfigConcurrentSafety(t *testing.T) {
	upd := New(Options{
		Role:             RoleAgent,
		BinaryPath:       filepath.Join(t.TempDir(), "agent-server"),
		SkipServiceCheck: true,
	})

	configs := []NetworkConfig{
		{Mode: NetworkModeDirect},
		{Mode: NetworkModeProxy, ProxyURL: "http://127.0.0.1:17890"},
		{Mode: NetworkModeMirror, MirrorURL: "https://mirror.example.com/"},
		{Mode: NetworkModeProxy, ProxyURL: "socks5h://user:pass@127.0.0.1:1080", NoProxy: "localhost"},
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				cfg := configs[(id+j)%len(configs)]
				if err := upd.SetNetworkConfig(cfg); err != nil {
					t.Errorf("SetNetworkConfig failed: %v", err)
				}
			}
		}(i)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				got := upd.NetworkConfig()
				switch got.Mode {
				case NetworkModeDirect, NetworkModeProxy, NetworkModeMirror:
				default:
					t.Errorf("unexpected mode %q", got.Mode)
				}
			}
		}()
	}
	wg.Wait()
}

func TestRestartScriptProcessSurvivalMigration(t *testing.T) {
	t.Run("darwin agent script migrates AbandonProcessGroup via bootout/bootstrap once then kickstarts", func(t *testing.T) {
		dir := t.TempDir()
		plistPath := filepath.Join(dir, "com.actrls.agent.test.plist")
		restartPlistPath := filepath.Join(dir, "com.actrls.agent.test.restart.plist")
		helperPath := filepath.Join(dir, "restart.sh")
		logPath := filepath.Join(dir, "self-update.log")
		callsLog := filepath.Join(dir, "launchctl.calls")
		loadedFlag := filepath.Join(dir, "loaded.flag")

		initialPlist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.actrls.agent.test</string>
  <key>KeepAlive</key>
  <true/>
</dict>
</plist>
`
		if err := os.WriteFile(plistPath, []byte(initialPlist), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(loadedFlag, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}

		mockLaunchctl := filepath.Join(dir, "mock-launchctl")
		writeFakeBinary(t, mockLaunchctl, []byte(fmt.Sprintf(`#!/usr/bin/env bash
CALLS=%s
LOADED=%s
echo "$*" >> "$CALLS"
case "$1" in
  print)
    if [[ -f "$LOADED" ]]; then
      echo "state = running"
      echo "    pid = %d"
      exit 0
    fi
    exit 1
    ;;
  bootout)
    if [[ "$2" == */com.actrls.agent.test ]]; then
      rm -f "$LOADED"
    fi
    exit 0
    ;;
  bootstrap)
    echo "1" > "$LOADED"
    exit 0
    ;;
  kickstart)
    echo "1" > "$LOADED"
    exit 0
    ;;
esac
exit 0
`, shellQuote(callsLog), shellQuote(loadedFlag), os.Getpid())))

		hooks := scriptHooks{
			launchctlBin:     mockLaunchctl,
			curlBin:          "curl",
			awkBin:           "awk",
			checkIntervalSec: 0,
			uid:              os.Getuid(),
		}
		if runtime.GOOS != "darwin" {
			// Provide portable mocks when executing on non-macOS hosts.
			mockPlistBuddy := filepath.Join(dir, "mock-plistbuddy")
			writeFakeBinary(t, mockPlistBuddy, []byte(`#!/usr/bin/env bash
FILE="${@: -1}"
awk '/<\/dict>/ { print "  <key>AbandonProcessGroup</key>"; print "  <true/>" } { print }' "$FILE" > "${FILE}.pb" && mv -f "${FILE}.pb" "$FILE"
`))
			mockPlutil := filepath.Join(dir, "mock-plutil")
			writeFakeBinary(t, mockPlutil, []byte("#!/usr/bin/env bash\nexit 0\n"))
			hooks.plistBuddyBin = mockPlistBuddy
			hooks.plutilBin = mockPlutil
		}

		plan := RestartPlan{
			Role:                     RoleAgent,
			BinaryPath:               filepath.Join(dir, "agent-server"),
			ServiceLabel:             "com.actrls.agent.test",
			ServiceName:              "actrls-agent-test",
			PreserveDetachedChildren: true,
			Delay:                    0,
			LogPath:                  logPath,
		}
		script := renderDarwinRestartScript(plan, "com.actrls.agent.test.restart", plistPath, restartPlistPath, helperPath, hooks)
		for _, want := range []string{"AbandonProcessGroup", "PlistBuddy", "plutil", "bootout", "bootstrap"} {
			if !strings.Contains(script, want) {
				t.Fatalf("expected darwin agent restart script to contain %q", want)
			}
		}

		// Run 1: plist lacks AbandonProcessGroup -> should patch, bootout, bootstrap.
		if err := os.WriteFile(helperPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("/bin/bash", "-n", helperPath).CombinedOutput(); err != nil {
			t.Fatalf("darwin agent script bash -n failed: %v (%s)", err, string(out))
		}
		if out, err := exec.Command("/bin/bash", helperPath).CombinedOutput(); err != nil {
			logData, _ := os.ReadFile(logPath)
			t.Fatalf("darwin agent script run 1 failed: %v\nout=%s\nlog=%s", err, string(out), string(logData))
		}

		patchedPlist, err := os.ReadFile(plistPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(patchedPlist), "<key>AbandonProcessGroup</key>") || !strings.Contains(string(patchedPlist), "<true/>") {
			t.Fatalf("expected AbandonProcessGroup=true in migrated plist, got:\n%s", string(patchedPlist))
		}
		if runtime.GOOS == "darwin" {
			if out, err := exec.Command("/usr/bin/plutil", "-lint", plistPath).CombinedOutput(); err != nil {
				t.Fatalf("migrated plist failed plutil -lint: %v (%s)", err, string(out))
			}
		}
		calls1, _ := os.ReadFile(callsLog)
		calls1Str := string(calls1)
		bootoutIdx := strings.Index(calls1Str, "bootout gui/")
		bootstrapIdx := strings.Index(calls1Str, "bootstrap gui/")
		if bootoutIdx < 0 || bootstrapIdx < 0 || bootoutIdx > bootstrapIdx {
			t.Fatalf("expected bootout before bootstrap on first migration, got calls:\n%s", calls1Str)
		}
		if strings.Contains(calls1Str, "kickstart") {
			t.Fatalf("expected no kickstart when migration succeeded via bootout/bootstrap, got calls:\n%s", calls1Str)
		}

		// Run 2: plist already has AbandonProcessGroup -> should kickstart directly without bootout/bootstrap.
		if err := os.WriteFile(callsLog, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(helperPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("/bin/bash", helperPath).CombinedOutput(); err != nil {
			logData, _ := os.ReadFile(logPath)
			t.Fatalf("darwin agent script run 2 failed: %v\nout=%s\nlog=%s", err, string(out), string(logData))
		}
		calls2, _ := os.ReadFile(callsLog)
		calls2Str := string(calls2)
		if !strings.Contains(calls2Str, "kickstart -k -p") {
			t.Fatalf("expected kickstart on already-migrated plist, got calls:\n%s", calls2Str)
		}
		if strings.Contains(calls2Str, "bootstrap gui/") {
			t.Fatalf("expected no bootstrap on already-migrated plist, got calls:\n%s", calls2Str)
		}
	})

	t.Run("darwin hub script omits AbandonProcessGroup migration", func(t *testing.T) {
		dir := t.TempDir()
		helperPath := filepath.Join(dir, "hub-restart.sh")
		plan := RestartPlan{
			Role:                     RoleHub,
			BinaryPath:               filepath.Join(dir, "hub"),
			ServiceLabel:             "com.actrls.hub.test",
			ServiceName:              "actrls-hub-test",
			PreserveDetachedChildren: false,
			LogPath:                  filepath.Join(dir, "self-update.log"),
		}
		script := renderDarwinRestartScript(plan, "com.actrls.hub.test.restart", filepath.Join(dir, "hub.plist"), filepath.Join(dir, "restart.plist"), helperPath, defaultScriptHooks())
		for _, forbidden := range []string{"AbandonProcessGroup", "PlistBuddy", "migrate_plist_abandon_process_group"} {
			if strings.Contains(script, forbidden) {
				t.Fatalf("darwin hub restart script must NOT contain %q", forbidden)
			}
		}
		if err := os.WriteFile(helperPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("/bin/bash", "-n", helperPath).CombinedOutput(); err != nil {
			t.Fatalf("darwin hub script bash -n failed: %v (%s)", err, string(out))
		}
	})

	t.Run("linux user agent script migrates KillMode=process preserving permissions and reloads daemon", func(t *testing.T) {
		dir := t.TempDir()
		unitPath := filepath.Join(dir, "actrls-agent-test.service")
		helperPath := filepath.Join(dir, "restart.sh")
		logPath := filepath.Join(dir, "self-update.log")
		callsLog := filepath.Join(dir, "systemctl.calls")

		initialUnit := `[Unit]
Description=ACtrls Agent Server

[Service]
Type=simple
ExecStart=/usr/local/bin/agent-server serve
Restart=always

[Install]
WantedBy=default.target
`
		if err := os.WriteFile(unitPath, []byte(initialUnit), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unitPath, 0o640); err != nil {
			t.Fatal(err)
		}

		mockSystemctl := filepath.Join(dir, "mock-systemctl")
		writeFakeBinary(t, mockSystemctl, []byte(fmt.Sprintf(`#!/usr/bin/env bash
echo "$*" >> %s
for arg in "$@"; do
  case "$arg" in
    is-active) exit 0 ;;
    show) echo "4242"; exit 0 ;;
  esac
done
exit 0
`, shellQuote(callsLog))))

		plan := RestartPlan{
			Role:                     RoleAgent,
			BinaryPath:               filepath.Join(dir, "agent-server"),
			ServiceLabel:             "com.actrls.agent.test",
			ServiceName:              "actrls-agent-test",
			SystemdSystem:            false,
			PreserveDetachedChildren: true,
			Delay:                    0,
			LogPath:                  logPath,
		}
		hooks := scriptHooks{
			systemctlBin:     mockSystemctl,
			curlBin:          "curl",
			unitPath:         unitPath,
			checkIntervalSec: 0,
		}
		script := renderLinuxRestartScript(plan, helperPath, hooks)
		for _, want := range []string{"KillMode=process", "migrate_unit_kill_mode", "daemon-reload"} {
			if !strings.Contains(script, want) {
				t.Fatalf("expected linux user agent restart script to contain %q", want)
			}
		}

		if err := os.WriteFile(helperPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("/bin/bash", "-n", helperPath).CombinedOutput(); err != nil {
			t.Fatalf("linux agent script bash -n failed: %v (%s)", err, string(out))
		}
		if out, err := exec.Command("/bin/bash", helperPath, "0").CombinedOutput(); err != nil {
			logData, _ := os.ReadFile(logPath)
			t.Fatalf("linux agent script failed: %v\nout=%s\nlog=%s", err, string(out), string(logData))
		}

		migratedUnit, err := os.ReadFile(unitPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(migratedUnit), "KillMode=process") != 1 {
			t.Fatalf("expected exactly one KillMode=process line in migrated unit, got:\n%s", string(migratedUnit))
		}
		info, err := os.Stat(unitPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o640 {
			t.Fatalf("expected unit permissions 0640 preserved, got %#o", info.Mode().Perm())
		}

		callsData, _ := os.ReadFile(callsLog)
		callsStr := string(callsData)
		reloadIdx := strings.Index(callsStr, "--user daemon-reload")
		restartIdx := strings.Index(callsStr, "--user restart actrls-agent-test.service")
		if reloadIdx < 0 || restartIdx < 0 || reloadIdx > restartIdx {
			t.Fatalf("expected daemon-reload before restart, got calls:\n%s", callsStr)
		}

		// Idempotency check: second run leaves content identical with a single KillMode=process.
		if err := os.WriteFile(helperPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("/bin/bash", helperPath, "0").CombinedOutput(); err != nil {
			t.Fatalf("linux agent script run 2 failed: %v (%s)", err, string(out))
		}
		afterSecond, err := os.ReadFile(unitPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterSecond) != string(migratedUnit) {
			t.Fatalf("expected idempotent unit migration, diff:\nbefore:\n%s\nafter:\n%s", string(migratedUnit), string(afterSecond))
		}
	})

	t.Run("linux hub and system-level scripts omit KillMode=process migration", func(t *testing.T) {
		dir := t.TempDir()
		cases := []struct {
			name string
			plan RestartPlan
		}{
			{
				name: "hub user systemd",
				plan: RestartPlan{
					Role:                     RoleHub,
					BinaryPath:               filepath.Join(dir, "hub"),
					ServiceName:              "actrls-hub-test",
					SystemdSystem:            false,
					PreserveDetachedChildren: false,
					LogPath:                  filepath.Join(dir, "self-update.log"),
				},
			},
			{
				name: "hub system systemd",
				plan: RestartPlan{
					Role:                     RoleHub,
					BinaryPath:               filepath.Join(dir, "hub"),
					ServiceName:              "actrls-hub-test",
					SystemdSystem:            true,
					PreserveDetachedChildren: false,
					LogPath:                  filepath.Join(dir, "self-update.log"),
				},
			},
			{
				name: "agent system systemd",
				plan: RestartPlan{
					Role:                     RoleAgent,
					BinaryPath:               filepath.Join(dir, "agent-server"),
					ServiceName:              "actrls-agent-test",
					SystemdSystem:            true,
					PreserveDetachedChildren: true,
					LogPath:                  filepath.Join(dir, "self-update.log"),
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				helperPath := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".sh")
				script := renderLinuxRestartScript(tc.plan, helperPath, defaultScriptHooks())
				for _, forbidden := range []string{"KillMode=process", "migrate_unit_kill_mode"} {
					if strings.Contains(script, forbidden) {
						t.Fatalf("%s script must NOT contain %q", tc.name, forbidden)
					}
				}
				if err := os.WriteFile(helperPath, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.Command("/bin/bash", "-n", helperPath).CombinedOutput(); err != nil {
					t.Fatalf("%s script bash -n failed: %v (%s)", tc.name, err, string(out))
				}
			})
		}
	})
}
