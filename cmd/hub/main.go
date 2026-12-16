package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/hub/auth"
	"github.com/66Ronghua99/Hydra/internal/hub/notify"
	"github.com/66Ronghua99/Hydra/internal/hub/relay"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	hubupdater "github.com/66Ronghua99/Hydra/internal/hub/updater"
	"github.com/66Ronghua99/Hydra/internal/hub/webui"
	"github.com/66Ronghua99/Hydra/internal/updater"
	"github.com/66Ronghua99/Hydra/internal/version"
)

const alertNotifyTimeout = 15 * time.Second

func main() {
	if len(os.Args) < 2 {
		log.Fatalf("usage: hub <init|serve|version> [flags]")
	}
	switch os.Args[1] {
	case "init":
		runInit(os.Args[2:])
	case "serve":
		runServe(os.Args[2:])
	case "version", "--version", "-version":
		fmt.Println(version.Current().String())
	default:
		log.Fatalf("unknown subcommand %q (expected init, serve, or version)", os.Args[1])
	}
}

func runInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	dbPath := fs.String("db", "hub.db", "SQLite database path")
	password := fs.String("password", "", "Owner login password (>= 8 chars; falls back to HYDRA_PASSWORD / ACTRLS_PASSWORD)")
	vaultPass := fs.String("vault-passphrase", "", "Owner vault passphrase for signing key derivation (>= 8 chars; falls back to HYDRA_VAULT_PASSPHRASE / ACTRLS_VAULT_PASSPHRASE)")
	if err := fs.Parse(args); err != nil {
		log.Fatalf("parse flags: %v", err)
	}

	pwVal := *password
	if pwVal == "" {
		pwVal = getenvRawFallback(os.Getenv, "HYDRA_PASSWORD", "ACTRLS_PASSWORD")
	}
	vaultVal := *vaultPass
	if vaultVal == "" {
		vaultVal = getenvRawFallback(os.Getenv, "HYDRA_VAULT_PASSPHRASE", "ACTRLS_VAULT_PASSPHRASE")
	}
	if len(pwVal) < 8 || len(vaultVal) < 8 {
		log.Fatalf("--password (or HYDRA_PASSWORD) and --vault-passphrase (or HYDRA_VAULT_PASSPHRASE) must both be at least 8 characters")
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer st.Close()

	pwHash, err := crypto.HashPassword(pwVal)
	if err != nil {
		log.Fatalf("hash password: %v", err)
	}
	totpSecret, err := crypto.GenerateTOTPSecret()
	if err != nil {
		log.Fatalf("totp secret: %v", err)
	}
	vaultSalt := make([]byte, 16)
	if _, err := rand.Read(vaultSalt); err != nil {
		log.Fatalf("generate vault salt: %v", err)
	}
	ownerPub, ownerPriv, err := crypto.DeriveOwnerKeyFromPassphrase(vaultVal, vaultSalt)
	if err != nil {
		log.Fatalf("derive owner key: %v", err)
	}
	clear(ownerPriv)

	jwtSecret := make([]byte, 32)
	if _, err := rand.Read(jwtSecret); err != nil {
		log.Fatalf("generate jwt secret: %v", err)
	}

	recoveryPlain, err := crypto.GenerateRecoveryCodes(8)
	if err != nil {
		log.Fatalf("recovery codes: %v", err)
	}
	recoveryHashes := make([]string, 0, len(recoveryPlain))
	for _, rc := range recoveryPlain {
		h, err := crypto.HashPassword(rc)
		if err != nil {
			log.Fatalf("hash recovery code: %v", err)
		}
		recoveryHashes = append(recoveryHashes, h)
	}

	if err := st.InitOwner(store.OwnerAuth{
		PasswordHash:   pwHash,
		TOTPSecret:     totpSecret,
		VaultSalt:      vaultSalt,
		OwnerPubKey:    crypto.EncodePublicKey(ownerPub),
		RecoveryHashes: recoveryHashes,
		JWTSecret:      jwtSecret,
	}); err != nil {
		log.Fatalf("init owner: %v", err)
	}

	fmt.Println("Hydra Hub initialized successfully.")
	fmt.Printf("TOTP Secret (add to authenticator app): %s\n", totpSecret)
	fmt.Printf("Owner Public Key Fingerprint: %s\n", crypto.PublicKeyFingerprint(ownerPub))
	fmt.Printf("Vault Salt (base64): %s\n", base64.StdEncoding.EncodeToString(vaultSalt))
	fmt.Println("Recovery Codes (save offline, shown once):")
	for _, rc := range recoveryPlain {
		fmt.Printf("  - %s\n", rc)
	}
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dbPath := fs.String("db", "hub.db", "SQLite database path")
	addr := fs.String("addr", ":8080", "Listen address")
	publicURL := fs.String("public-url", "https://localhost:8080", "External Hub URL")
	secureCookies := fs.Bool("secure-cookies", true, "Set Secure flag on auth cookies")
	tlsCert := fs.String("tls-cert", "", "Optional TLS certificate PEM path (for direct HTTPS)")
	tlsKey := fs.String("tls-key", "", "Optional TLS private key PEM path")
	updateRepo := fs.String("update-repo", updater.DefaultRepo, "GitHub owner/repo for release and dev self-updates")
	updateMode := fs.String("update-mode", "", "Update network acceleration mode (direct|proxy|mirror; falls back to HYDRA_HUB_UPDATE_MODE)")
	updateProxy := fs.String("update-proxy", "", "Update HTTP/HTTPS/SOCKS5 proxy URL (falls back to HYDRA_HUB_UPDATE_PROXY)")
	updateMirror := fs.String("update-mirror", "", "Update HTTPS mirror base URL (falls back to HYDRA_HUB_UPDATE_MIRROR)")
	hubServiceLabel := fs.String("hub-service-label", updater.DefaultHubLabel, "macOS launchd service label for Hub self-updates")
	hubServiceName := fs.String("hub-service-name", updater.DefaultHubService, "Linux systemd unit name for Hub self-updates")
	hubSystemdSystem := fs.Bool("hub-systemd-system", false, "Use system-wide systemd unit instead of user unit for Hub self-updates")
	if err := fs.Parse(args); err != nil {
		log.Fatalf("parse flags: %v", err)
	}

	if (*tlsCert == "") != (*tlsKey == "") {
		log.Fatalf("--tls-cert and --tls-key must either both be provided or both be empty")
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer st.Close()

	netCfg, netSource, netUpdatedAt, err := resolveInitialNetworkConfig(st, *updateMode, *updateProxy, *updateMirror, os.Getenv)
	if err != nil {
		log.Fatalf("invalid hub update network config: %v", err)
	}
	if netCfg.Mode != updater.NetworkModeDirect {
		maskedProxy, _ := updater.RedactProxyURL(netCfg.ProxyURL)
		log.Printf("Hub update network acceleration active: mode=%s source=%s proxy=%q mirror=%q", netCfg.Mode, netSource, maskedProxy, netCfg.MirrorURL)
	}

	disp := notify.NewDispatcher(st, nil)
	authSvc := auth.NewService(st, *secureCookies, func(title, body string) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), alertNotifyTimeout)
			defer cancel()
			disp.Send(ctx, title, body, *publicURL)
		}()
	})
	router := relay.NewRouter(st, authSvc, disp, *publicURL)

	hubSelfUpdater := updater.New(updater.Options{
		Role:          updater.RoleHub,
		Repo:          *updateRepo,
		ServiceLabel:  *hubServiceLabel,
		ServiceName:   *hubServiceName,
		SystemdSystem: *hubSystemdSystem,
		HealthURL:     deriveLocalHealthURL(*addr, *tlsCert != ""),
		NetworkConfig: netCfg,
	})
	rolloutCoord := hubupdater.NewCoordinator(hubupdater.CoordinatorOptions{
		Repo:       *updateRepo,
		Store:      st,
		Router:     router,
		HubUpdater: hubSelfUpdater,
	})
	router.SetOnMachineConnected(rolloutCoord.OnMachineConnected)
	manifestSvc := hubupdater.NewManifestService(hubupdater.ManifestOptions{
		Repo:          *updateRepo,
		Store:         st,
		Router:        router,
		HubUpdater:    hubSelfUpdater,
		Rollouts:      rolloutCoord,
		NetworkConfig: netCfg,
	})
	updateHandler := hubupdater.NewHandler(hubupdater.HandlerOptions{
		Auth:                   authSvc,
		Store:                  st,
		Manifests:              manifestSvc,
		Coordinator:            rolloutCoord,
		HubUpdater:             hubSelfUpdater,
		InitialNetworkConfig:   netCfg,
		NetworkConfigSource:    netSource,
		NetworkConfigUpdatedAt: netUpdatedAt,
	})

	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	router.RegisterRoutes(mux)
	updateHandler.RegisterRoutes(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("/", webui.Handler())

	srv := &http.Server{
		Addr:              *addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	shutdownDone := make(chan struct{})
	stopWatcher := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		select {
		case <-sigCh:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := srv.Shutdown(ctx); err != nil {
				log.Printf("graceful shutdown error: %v", err)
			}
		case <-stopWatcher:
		}
	}()

	log.Printf("Hydra Hub listening on %s", *addr)
	var serveErr error
	if *tlsCert != "" && *tlsKey != "" {
		serveErr = srv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		serveErr = srv.ListenAndServe()
	}

	close(stopWatcher)
	<-shutdownDone

	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		log.Fatalf("listen: %v", serveErr)
	}
}

// deriveLocalHealthURL computes a loopback /healthz URL for post-restart Hub verification.
// When direct TLS is enabled on Hub, returns empty so the detached updater falls back to
// OS-service PID stability checks rather than failing TLS SAN verification on 127.0.0.1.
func deriveLocalHealthURL(addr string, tlsEnabled bool) string {
	if tlsEnabled {
		return ""
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || strings.TrimSpace(port) == "" {
		return ""
	}
	host = strings.TrimSpace(host)
	switch {
	case host == "" || host == "0.0.0.0" || host == "::":
		host = "127.0.0.1"
	case strings.EqualFold(host, "localhost"):
		host = "localhost"
	default:
		parsed, parseErr := netip.ParseAddr(host)
		if parseErr != nil || !parsed.Unmap().IsLoopback() {
			return ""
		}
		host = parsed.Unmap().String()
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

// resolveInitialNetworkConfig resolves Hub's initial update network acceleration config
// with strict precedence: persisted hub_settings ("store") > CLI flags ("flag") >
// env vars ("env") > default ("direct").
func resolveInitialNetworkConfig(
	st *store.Store,
	flagMode, flagProxy, flagMirror string,
	getenv func(string) string,
) (updater.NetworkConfig, string, int64, error) {
	if st != nil {
		raw, updatedAt, found, err := st.GetHubSetting(hubupdater.HubSettingNetworkAccel)
		if err != nil {
			return updater.NetworkConfig{}, "", 0, fmt.Errorf("read hub_settings[%s]: %w", hubupdater.HubSettingNetworkAccel, err)
		}
		if found {
			var cfg updater.NetworkConfig
			if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
				return updater.NetworkConfig{}, "", 0, fmt.Errorf("decode hub_settings[%s]: %w", hubupdater.HubSettingNetworkAccel, err)
			}
			if err := updater.ValidateNetworkConfig(cfg, false); err != nil {
				return updater.NetworkConfig{}, "", 0, fmt.Errorf("source=store: %w", err)
			}
			return updater.NormalizeNetworkConfig(cfg), "store", updatedAt, nil
		}
	}

	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	fMode := strings.TrimSpace(flagMode)
	fProxy := strings.TrimSpace(flagProxy)
	fMirror := strings.TrimSpace(flagMirror)
	eMode := getenvTrimFallback(getenv, "HYDRA_HUB_UPDATE_MODE", "ACTRLS_HUB_UPDATE_MODE")
	eProxy := getenvTrimFallback(getenv, "HYDRA_HUB_UPDATE_PROXY", "ACTRLS_HUB_UPDATE_PROXY")
	eMirror := getenvTrimFallback(getenv, "HYDRA_HUB_UPDATE_MIRROR", "ACTRLS_HUB_UPDATE_MIRROR")

	hasFlag := fMode != "" || fProxy != "" || fMirror != ""
	hasEnv := eMode != "" || eProxy != "" || eMirror != ""

	var cfg updater.NetworkConfig
	source := "default"
	switch {
	case hasFlag:
		source = "flag"
		mode := fMode
		if mode == "" {
			mode = eMode
		}
		proxyURL := fProxy
		mirrorURL := fMirror
		switch updater.NetworkMode(mode) {
		case updater.NetworkModeProxy:
			if proxyURL == "" {
				proxyURL = eProxy
			}
		case updater.NetworkModeMirror:
			if mirrorURL == "" {
				mirrorURL = eMirror
			}
		case "":
			if proxyURL == "" {
				proxyURL = eProxy
			}
			if mirrorURL == "" {
				mirrorURL = eMirror
			}
		}
		cfg = updater.NetworkConfig{
			Mode:      updater.NetworkMode(mode),
			ProxyURL:  proxyURL,
			MirrorURL: mirrorURL,
		}
	case hasEnv:
		source = "env"
		cfg = updater.NetworkConfig{
			Mode:      updater.NetworkMode(eMode),
			ProxyURL:  eProxy,
			MirrorURL: eMirror,
		}
	default:
		cfg = updater.NetworkConfig{Mode: updater.NetworkModeDirect}
	}

	if err := updater.ValidateNetworkConfig(cfg, false); err != nil {
		return updater.NetworkConfig{}, "", 0, fmt.Errorf("source=%s: %w", source, err)
	}
	return updater.NormalizeNetworkConfig(cfg), source, 0, nil
}

func getenvRawFallback(getenv func(string) string, primary, legacy string) string {
	if v := getenv(primary); v != "" {
		return v
	}
	return getenv(legacy)
}

func getenvTrimFallback(getenv func(string) string, primary, legacy string) string {
	if v := strings.TrimSpace(getenv(primary)); v != "" {
		return v
	}
	return strings.TrimSpace(getenv(legacy))
}
