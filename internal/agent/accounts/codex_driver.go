package accounts

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	reHTTPSURL       = regexp.MustCompile(`https://[^\s"'<>)\]]+`)
	reDeviceUserCode = regexp.MustCompile(`\b([A-Z0-9]{4,5}-[A-Z0-9]{4,5})\b`)
)

// CodexDriverOptions configures a CodexDriver.
type CodexDriverOptions struct {
	Binary           string
	CodexHome        string // overrides $CODEX_HOME / ~/.codex for testing
	ProxyEnvProvider func() []string
	Now              func() time.Time
}

// CodexDriver manages Codex OAuth credentials ($CODEX_HOME/auth.json), JWT metadata,
// config.toml keyring detection, isolated device-auth login, and isolated status keep-alive.
type CodexDriver struct {
	binary    string
	codexHome string
	proxyEnv  func() []string
	now       func() time.Time
}

// NewCodexDriver constructs a CodexDriver with safe defaults.
func NewCodexDriver(opts CodexDriverOptions) *CodexDriver {
	bin := strings.TrimSpace(opts.Binary)
	if bin == "" {
		bin = "codex"
	}
	codexHome := strings.TrimSpace(opts.CodexHome)
	if codexHome == "" {
		if envHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); envHome != "" {
			codexHome = envHome
		} else if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			codexHome = filepath.Join(home, ".codex")
		}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &CodexDriver{
		binary:    bin,
		codexHome: codexHome,
		proxyEnv:  opts.ProxyEnvProvider,
		now:       nowFn,
	}
}

func (d *CodexDriver) CLI() string             { return CLICodex }
func (d *CodexDriver) Supported() bool         { return d.codexHome != "" }
func (d *CodexDriver) StorageBackend() string  { return BackendFile }
func (d *CodexDriver) SharedActiveStore() bool { return false }

func (d *CodexDriver) authPath() string {
	return filepath.Join(d.codexHome, "auth.json")
}

func (d *CodexDriver) configPath() string {
	return filepath.Join(d.codexHome, "config.toml")
}

// Warning checks $CODEX_HOME/config.toml for cli_auth_credentials_store = "keyring".
func (d *CodexDriver) Warning(_ context.Context) string {
	if d.codexHome == "" {
		return "CODEX_HOME could not be resolved"
	}
	raw, err := readBoundedFile(d.configPath(), maxConfigFileBytes)
	if err != nil {
		return ""
	}
	if codexConfigUsesKeyring(string(raw)) {
		return `Codex config.toml sets cli_auth_credentials_store = "keyring"; switch to "file" or "auto" for file-based multi-account switching.`
	}
	return ""
}

func codexConfigUsesKeyring(tomlText string) bool {
	scanner := bufio.NewScanner(strings.NewReader(tomlText))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if key != "cli_auth_credentials_store" {
			continue
		}
		val = strings.Trim(val, `"'`)
		if strings.EqualFold(strings.TrimSpace(val), "keyring") {
			return true
		}
	}
	return false
}

func (d *CodexDriver) ReadActive(_ context.Context) (*CredentialPayload, error) {
	if d.codexHome == "" {
		return nil, nil
	}
	raw, err := readBoundedFile(d.authPath(), maxCredentialFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	return &CredentialPayload{
		Format: StorageFormatFile,
		Data:   raw,
	}, nil
}

func (d *CodexDriver) WriteActive(_ context.Context, payload CredentialPayload) error {
	if d.codexHome == "" {
		return fmt.Errorf("codex home directory is not configured")
	}
	if len(bytes.TrimSpace(payload.Data)) == 0 {
		return fmt.Errorf("%w: empty codex credential payload", ErrInvalidInput)
	}
	return writeFileAtomic(d.authPath(), payload.Data, 0o600)
}

func (d *CodexDriver) ClearActive(_ context.Context) error {
	if d.codexHome == "" {
		return nil
	}
	if err := os.Remove(d.authPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ExtractMetadata decodes Codex auth.json JWT claims locally without network calls.
func (d *CodexDriver) ExtractMetadata(payload CredentialPayload) ExtractedMeta {
	return ParseCodexAuthMetadata(payload.Data, d.now())
}

// ParseCodexAuthMetadata extracts non-secret metadata (email, plan tier, auth method, expiry)
// from a Codex auth.json payload by decoding the JWT payload segment locally.
func ParseCodexAuthMetadata(raw []byte, now time.Time) ExtractedMeta {
	var meta ExtractedMeta
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		meta.Status = StatusUnknown
		return meta
	}

	if authMode, _ := doc["auth_mode"].(string); strings.TrimSpace(authMode) != "" {
		meta.AuthMethod = strings.TrimSpace(authMode)
	}

	var idToken, accessToken string
	if tokens, ok := doc["tokens"].(map[string]any); ok {
		if s, _ := tokens["id_token"].(string); s != "" {
			idToken = s
		}
		if s, _ := tokens["access_token"].(string); s != "" {
			accessToken = s
		}
		if meta.AuthMethod == "" {
			meta.AuthMethod = "chatgpt"
		}
	}
	if idToken == "" {
		if s, _ := doc["id_token"].(string); s != "" {
			idToken = s
		}
	}
	if accessToken == "" {
		if s, _ := doc["access_token"].(string); s != "" {
			accessToken = s
		}
	}
	if meta.AuthMethod == "" {
		if apiKey, _ := doc["OPENAI_API_KEY"].(string); strings.TrimSpace(apiKey) != "" {
			meta.AuthMethod = "api_key"
		}
	}

	if idToken != "" {
		if claims, err := decodeJWTPayload(idToken); err == nil {
			applyCodexJWTClaims(&meta, claims)
		}
	}
	if accessToken != "" && (meta.ExpiresAt == 0 || meta.Email == "" || meta.Tier == "") {
		if claims, err := decodeJWTPayload(accessToken); err == nil {
			applyCodexJWTClaims(&meta, claims)
		}
	}

	meta.Status = statusFromExpiry(meta.ExpiresAt, now)
	return meta
}

func decodeJWTPayload(jwt string) (map[string]any, error) {
	parts := strings.Split(strings.TrimSpace(jwt), ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("malformed jwt")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	var claims map[string]any
	if err := json.Unmarshal(decoded, &claims); err != nil {
		return nil, err
	}
	return claims, nil
}

func applyCodexJWTClaims(meta *ExtractedMeta, claims map[string]any) {
	if meta.Email == "" {
		if email, _ := claims["email"].(string); strings.TrimSpace(email) != "" {
			meta.Email = strings.TrimSpace(email)
		}
	}
	if meta.Tier == "" {
		// Support both nested OpenAI auth claim object and flat claim key.
		if authObj, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
			if plan, _ := authObj["chatgpt_plan_type"].(string); strings.TrimSpace(plan) != "" {
				meta.Tier = strings.TrimSpace(plan)
			}
		}
		if meta.Tier == "" {
			if plan, _ := claims["https://api.openai.com/auth.chatgpt_plan_type"].(string); strings.TrimSpace(plan) != "" {
				meta.Tier = strings.TrimSpace(plan)
			}
		}
	}
	if meta.ExpiresAt == 0 {
		switch v := claims["exp"].(type) {
		case float64:
			if v > 0 {
				meta.ExpiresAt = int64(v)
			}
		case json.Number:
			if n, err := v.Int64(); err == nil && n > 0 {
				meta.ExpiresAt = n
			}
		}
	}
}

func (d *CodexDriver) buildSubprocessEnv(extra ...string) []string {
	var proxy []string
	if d.proxyEnv != nil {
		proxy = d.proxyEnv()
	}
	combined := make([]string, 0, len(proxy)+len(extra))
	combined = append(combined, proxy...)
	combined = append(combined, extra...)
	return mergeEnv(os.Environ(), combined...)
}

// ProbeAndRefresh runs `codex login status` inside an isolated 0700 temp CODEX_HOME,
// capturing any refreshed auth.json without touching the active account.
func (d *CodexDriver) ProbeAndRefresh(ctx context.Context, payload CredentialPayload, _ bool) (*ProbeResult, error) {
	tmpDir, err := os.MkdirTemp("", "hydra-codex-probe-*")
	if err != nil {
		return nil, fmt.Errorf("create isolated codex dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return nil, err
	}
	tmpAuth := filepath.Join(tmpDir, "auth.json")
	if err := writeFileAtomic(tmpAuth, payload.Data, 0o600); err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	defer cancel()

	cmd := newGroupCommand(d.binary, "login", "status")
	cmd.Env = d.buildSubprocessEnv("CODEX_HOME=" + tmpDir)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf

	if err := cmd.Start(); err != nil {
		return &ProbeResult{
			Status:        StatusError,
			StatusMessage: RedactSecrets("codex login status failed to start: " + err.Error()),
		}, nil
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-probeCtx.Done():
		killProcessGroup(cmd)
		<-waitDone
		waitErr = probeCtx.Err()
	}

	res := &ProbeResult{
		RefreshedAt: d.now().Unix(),
	}

	currentData := payload.Data
	if refreshed, rErr := readBoundedFile(tmpAuth, maxCredentialFileBytes); rErr == nil && len(bytes.TrimSpace(refreshed)) > 0 {
		if !bytes.Equal(bytes.TrimSpace(refreshed), bytes.TrimSpace(payload.Data)) {
			res.UpdatedPayload = &CredentialPayload{
				Format: StorageFormatFile,
				Data:   refreshed,
			}
			currentData = refreshed
		}
	}

	meta := ParseCodexAuthMetadata(currentData, d.now())
	res.Metadata = &meta

	cleanOut := RedactSecrets(outBuf.String())
	if waitErr == nil {
		lower := strings.ToLower(cleanOut)
		if strings.Contains(lower, "not logged in") || strings.Contains(lower, "logged out") {
			res.Status = StatusExpired
			res.StatusMessage = cleanOut
		} else {
			res.Status = StatusValid
			res.CredentialsValid = true
			if cleanOut != "" {
				res.StatusMessage = cleanOut
			}
		}
	} else if errors.Is(waitErr, context.DeadlineExceeded) {
		res.Status = StatusError
		res.StatusMessage = "codex login status timed out"
	} else {
		lower := strings.ToLower(cleanOut)
		if strings.Contains(lower, "expired") || strings.Contains(lower, "not logged in") || strings.Contains(lower, "unauthorized") {
			res.Status = StatusExpired
		} else {
			res.Status = StatusError
		}
		if cleanOut != "" {
			res.StatusMessage = cleanOut
		} else {
			res.StatusMessage = RedactSecrets(waitErr.Error())
		}
	}
	return res, nil
}

// StartLogin runs `codex login --device-auth` inside an isolated 0700 temp CODEX_HOME.
func (d *CodexDriver) StartLogin(ctx context.Context, opts LoginStartOptions) (*RunningLogin, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultLoginTTL
	}
	tmpDir, err := os.MkdirTemp("", "hydra-codex-login-*")
	if err != nil {
		return nil, fmt.Errorf("create isolated codex login dir: %w", err)
	}
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	cmd := newGroupCommand(d.binary, "login", "--device-auth")
	cmd.Env = d.buildSubprocessEnv("CODEX_HOME=" + tmpDir)

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		cancel()
		_ = pr.Close()
		_ = pw.Close()
		_ = os.RemoveAll(tmpDir)
		return nil, fmt.Errorf("start codex login --device-auth: %w", err)
	}

	doneCh := make(chan LoginResult, 1)
	var cancelOnce sync.Once
	cancelled := make(chan struct{})
	cancelFn := func() {
		cancelOnce.Do(func() {
			close(cancelled)
			cancel()
		})
	}

	// Stream stdout/stderr to extract verification URL and one-time user code.
	var parseWG sync.WaitGroup
	var lastMsgMu sync.Mutex
	var lastLine string
	parseWG.Add(1)
	go func() {
		defer parseWG.Done()
		defer pr.Close()
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 4096), 64*1024)
		var authURL, userCode string
		for scanner.Scan() {
			clean := strings.TrimSpace(stripANSI(scanner.Text()))
			if clean == "" {
				continue
			}
			lastMsgMu.Lock()
			lastLine = clean
			lastMsgMu.Unlock()

			updated := false
			if authURL == "" {
				if m := reHTTPSURL.FindString(clean); m != "" {
					authURL = strings.TrimRight(m, ".,;:")
					updated = true
				}
			}
			if userCode == "" {
				if m := reDeviceUserCode.FindStringSubmatch(clean); len(m) > 1 {
					userCode = m[1]
					updated = true
				}
			}
			if updated && opts.OnUpdate != nil {
				opts.OnUpdate(LoginUpdate{
					State:          LoginStateAwaitingUser,
					AuthURL:        authURL,
					UserCode:       userCode,
					NeedsCodeInput: false,
					Message:        "Open the verification URL and enter the one-time code to complete Codex sign-in.",
				})
			}
		}
	}()

	go func() {
		defer os.RemoveAll(tmpDir)
		defer cancel()

		waitDone := make(chan error, 1)
		go func() {
			err := cmd.Wait()
			_ = pw.Close()
			waitDone <- err
		}()

		var waitErr error
		select {
		case waitErr = <-waitDone:
		case <-runCtx.Done():
			killProcessGroup(cmd)
			waitErr = <-waitDone
		}
		parseWG.Wait()

		select {
		case <-cancelled:
			doneCh <- LoginResult{State: LoginStateCancelled, Message: "Login cancelled"}
			return
		default:
		}

		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			doneCh <- LoginResult{State: LoginStateExpired, Message: "Device login timed out"}
			return
		}

		if waitErr != nil {
			lastMsgMu.Lock()
			msg := lastLine
			lastMsgMu.Unlock()
			if msg == "" {
				msg = waitErr.Error()
			}
			doneCh <- LoginResult{
				State:   LoginStateFailed,
				Err:     waitErr,
				Message: RedactSecrets(msg),
			}
			return
		}

		raw, rErr := readBoundedFile(filepath.Join(tmpDir, "auth.json"), maxCredentialFileBytes)
		if rErr != nil || len(bytes.TrimSpace(raw)) == 0 {
			doneCh <- LoginResult{
				State:   LoginStateFailed,
				Err:     fmt.Errorf("codex login completed but auth.json was not written"),
				Message: "Codex login finished without producing credentials",
			}
			return
		}
		doneCh <- LoginResult{
			State: LoginStateSucceeded,
			Payload: &CredentialPayload{
				Format: StorageFormatFile,
				Data:   raw,
			},
			Message: "Codex login succeeded",
		}
	}()

	return &RunningLogin{
		Mode:           LoginModeDeviceAuth,
		NeedsCodeInput: false,
		Cancel:         cancelFn,
		Done:           doneCh,
	}, nil
}
