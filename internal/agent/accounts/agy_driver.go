package accounts

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// AgyDriverOptions configures an AgyDriver.
type AgyDriverOptions struct {
	Binary           string
	Backend          AgyCredentialBackend // optional override for testing
	HomeDir          string               // optional override for default backend
	Keychain         KeychainStore        // optional KeychainStore for darwin
	ProxyEnvProvider func() []string
	Now              func() time.Time
}

// AgyDriver manages Antigravity OAuth credentials across headless Linux (file + SSH_CONNECTION)
// and macOS (Keychain), including defensive `agy usage --json` parsing and `--no-browser` login.
type AgyDriver struct {
	binary   string
	backend  AgyCredentialBackend
	proxyEnv func() []string
	now      func() time.Time
}

// NewAgyDriver constructs an AgyDriver using the OS-appropriate default backend unless overridden.
func NewAgyDriver(opts AgyDriverOptions) *AgyDriver {
	bin := strings.TrimSpace(opts.Binary)
	if bin == "" {
		bin = "agy"
	}
	backend := opts.Backend
	if backend == nil {
		homeDir := strings.TrimSpace(opts.HomeDir)
		if homeDir == "" {
			homeDir, _ = os.UserHomeDir()
		}
		switch runtime.GOOS {
		case "linux":
			backend = NewLinuxFileAgyBackend(homeDir)
		case "darwin":
			backend = NewMacOSKeychainAgyBackend(homeDir, opts.Keychain)
		default:
			backend = unsupportedAgyBackend{}
		}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &AgyDriver{
		binary:   bin,
		backend:  backend,
		proxyEnv: opts.ProxyEnvProvider,
		now:      nowFn,
	}
}

func (d *AgyDriver) CLI() string             { return CLIAgy }
func (d *AgyDriver) Supported() bool         { return d.backend != nil && d.backend.Supported() }
func (d *AgyDriver) StorageBackend() string  { return d.backend.BackendName() }
func (d *AgyDriver) SharedActiveStore() bool { return d.backend.SharedActiveStore() }
func (d *AgyDriver) Warning(_ context.Context) string {
	if !d.Supported() {
		return "Antigravity account switching is only supported on Linux and macOS."
	}
	return ""
}

func (d *AgyDriver) ReadActive(ctx context.Context) (*CredentialPayload, error) {
	if !d.Supported() {
		return nil, nil
	}
	return d.backend.ReadActive(ctx)
}

func (d *AgyDriver) WriteActive(ctx context.Context, payload CredentialPayload) error {
	if !d.Supported() {
		return fmt.Errorf("%w: antigravity backend unsupported", ErrUnsupportedCLI)
	}
	return d.backend.WriteActive(ctx, payload)
}

func (d *AgyDriver) ClearActive(ctx context.Context) error {
	if !d.Supported() {
		return nil
	}
	return d.backend.ClearActive(ctx)
}

func (d *AgyDriver) ExtractMetadata(payload CredentialPayload) ExtractedMeta {
	return ParseAgyTokenMetadata(payload.Data, d.now())
}

// ParseAgyTokenMetadata extracts non-secret metadata (id_token_email, tier_display_name,
// auth_method, token.expiry) directly from an Antigravity token JSON payload.
func ParseAgyTokenMetadata(raw []byte, now time.Time) ExtractedMeta {
	var meta ExtractedMeta
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		meta.Status = StatusUnknown
		return meta
	}

	if email, _ := doc["id_token_email"].(string); strings.TrimSpace(email) != "" {
		meta.Email = strings.TrimSpace(email)
	} else if email, _ := doc["email"].(string); strings.TrimSpace(email) != "" {
		meta.Email = strings.TrimSpace(email)
	}
	if tier, _ := doc["tier_display_name"].(string); strings.TrimSpace(tier) != "" {
		meta.Tier = strings.TrimSpace(tier)
	} else if tier, _ := doc["tier"].(string); strings.TrimSpace(tier) != "" {
		meta.Tier = strings.TrimSpace(tier)
	}
	if method, _ := doc["auth_method"].(string); strings.TrimSpace(method) != "" {
		meta.AuthMethod = strings.TrimSpace(method)
	}

	if tokObj, ok := doc["token"].(map[string]any); ok {
		meta.ExpiresAt = parseExpiryValue(tokObj["expiry"])
	}
	if meta.ExpiresAt == 0 {
		meta.ExpiresAt = parseExpiryValue(doc["expiry"])
	}
	meta.Status = statusFromExpiry(meta.ExpiresAt, now)
	return meta
}

func parseExpiryValue(v any) int64 {
	switch t := v.(type) {
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0
		}
		if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return parsed.Unix()
		}
		if parsed, err := time.Parse(time.RFC3339, s); err == nil {
			return parsed.Unix()
		}
	case float64:
		if t > 0 {
			return int64(t)
		}
	case json.Number:
		if n, err := t.Int64(); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// ParseAgyUsageJSON defensively extracts Antigravity quota groups & buckets from
// `agy usage --json` stdout, ignoring leading ANSI/OSC sequences or warning lines.
func ParseAgyUsageJSON(raw []byte, now time.Time) (*protocol.CLIAccountQuota, error) {
	clean := stripANSI(string(raw))
	type rawUsageDoc struct {
		Command struct {
			Data struct {
				Groups []protocol.CLIAccountQuotaGroup `json:"groups"`
			} `json:"data"`
		} `json:"command"`
		Data struct {
			Groups []protocol.CLIAccountQuotaGroup `json:"groups"`
		} `json:"data"`
		Groups []protocol.CLIAccountQuotaGroup `json:"groups"`
	}

	// Scan for every '{' and attempt to decode a balanced JSON object with groups.
	var parsedGroups []protocol.CLIAccountQuotaGroup
	found := false
	for i := 0; i < len(clean); i++ {
		if clean[i] != '{' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(clean[i:]))
		var doc rawUsageDoc
		if err := dec.Decode(&doc); err != nil {
			continue
		}
		switch {
		case len(doc.Command.Data.Groups) > 0:
			parsedGroups = doc.Command.Data.Groups
			found = true
		case len(doc.Data.Groups) > 0:
			parsedGroups = doc.Data.Groups
			found = true
		case len(doc.Groups) > 0:
			parsedGroups = doc.Groups
			found = true
		}
		if found {
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("no quota groups found in agy usage output")
	}

	// Sanitize strings to ensure no accidental secret leakage.
	groups := make([]protocol.CLIAccountQuotaGroup, 0, len(parsedGroups))
	for _, g := range parsedGroups {
		buckets := make([]protocol.CLIAccountQuotaBucket, 0, len(g.Buckets))
		for _, b := range g.Buckets {
			frac := b.RemainingFraction
			if frac < 0 {
				frac = 0
			} else if frac > 1 {
				frac = 1
			}
			buckets = append(buckets, protocol.CLIAccountQuotaBucket{
				ID:                strings.TrimSpace(b.ID),
				Name:              strings.TrimSpace(b.Name),
				Window:            strings.TrimSpace(b.Window),
				RemainingFraction: frac,
				ResetTime:         strings.TrimSpace(b.ResetTime),
				Description:       RedactSecrets(b.Description),
			})
		}
		groups = append(groups, protocol.CLIAccountQuotaGroup{
			Name:        strings.TrimSpace(g.Name),
			Description: RedactSecrets(g.Description),
			Buckets:     buckets,
		})
	}
	return &protocol.CLIAccountQuota{
		UpdatedAt: now.Unix(),
		Groups:    groups,
	}, nil
}

func (d *AgyDriver) buildSubprocessEnv(extra ...string) []string {
	var proxy []string
	if d.proxyEnv != nil {
		proxy = d.proxyEnv()
	}
	combined := make([]string, 0, len(proxy)+len(extra)+1)
	combined = append(combined, proxy...)
	if d.backend != nil && d.backend.BackendName() == BackendLinuxFile {
		combined = append(combined, AgyLinuxSSHConnectionEnv)
	}
	combined = append(combined, extra...)
	return mergeEnv(os.Environ(), combined...)
}

func (d *AgyDriver) runSubprocess(ctx context.Context, env []string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	opCtx, cancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	defer cancel()

	cmd := newGroupCommand(d.binary, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	if err := cmd.Start(); err != nil {
		return "", err
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-opCtx.Done():
		killProcessGroup(cmd)
		<-waitDone
		waitErr = opCtx.Err()
	}
	return out.String(), waitErr
}

// ProbeAndRefresh checks Antigravity login status and fetches quota (`agy usage --json`).
// On Linux (linux_file), this runs in a 100% isolated 0700 temp HOME with SSH_CONNECTION injected.
// On macOS (macos_keychain), Manager has already serialized access and prepared the active Keychain.
func (d *AgyDriver) ProbeAndRefresh(ctx context.Context, payload CredentialPayload, _ bool) (*ProbeResult, error) {
	if !d.Supported() {
		return nil, fmt.Errorf("%w: antigravity backend unsupported", ErrUnsupportedCLI)
	}

	var env []string
	var readBack func(context.Context) (*CredentialPayload, error)
	if !d.SharedActiveStore() {
		tmpHome, err := os.MkdirTemp("", "hydra-agy-probe-*")
		if err != nil {
			return nil, fmt.Errorf("create isolated agy home: %w", err)
		}
		defer os.RemoveAll(tmpHome)
		if err := os.Chmod(tmpHome, 0o700); err != nil {
			return nil, err
		}
		isoBackend := NewLinuxFileAgyBackend(tmpHome)
		if err := isoBackend.WriteActive(ctx, payload); err != nil {
			return nil, err
		}
		env = d.buildSubprocessEnv("HOME=" + tmpHome)
		readBack = isoBackend.ReadActive
	} else {
		env = d.buildSubprocessEnv()
		readBack = d.backend.ReadActive
	}

	statusOut, statusErr := d.runSubprocess(ctx, env, "login", "--status")
	usageOut, usageErr := d.runSubprocess(ctx, env, "usage", "--json")

	res := &ProbeResult{
		RefreshedAt: d.now().Unix(),
	}

	currentPayload := payload
	if refreshed, rErr := readBack(ctx); rErr == nil && refreshed != nil && len(bytes.TrimSpace(refreshed.Data)) > 0 {
		if !bytes.Equal(bytes.TrimSpace(refreshed.Data), bytes.TrimSpace(payload.Data)) || refreshed.Format != payload.Format {
			res.UpdatedPayload = refreshed
			currentPayload = *refreshed
		}
	}

	meta := ParseAgyTokenMetadata(currentPayload.Data, d.now())
	res.Metadata = &meta

	if usageErr == nil {
		if q, qErr := ParseAgyUsageJSON([]byte(usageOut), d.now()); qErr == nil {
			res.Quota = q
		}
	}

	cleanStatus := RedactSecrets(statusOut)
	if statusErr == nil {
		lower := strings.ToLower(cleanStatus)
		if strings.Contains(lower, "not logged in") || strings.Contains(lower, "logged out") || strings.Contains(lower, "expired") {
			res.Status = StatusExpired
			res.StatusMessage = cleanStatus
		} else {
			res.Status = StatusValid
			res.CredentialsValid = true
			if cleanStatus != "" {
				res.StatusMessage = cleanStatus
			}
		}
	} else if errors.Is(statusErr, context.DeadlineExceeded) {
		res.Status = StatusError
		res.StatusMessage = "agy login --status timed out"
	} else {
		lower := strings.ToLower(cleanStatus)
		if strings.Contains(lower, "expired") || strings.Contains(lower, "not logged in") || strings.Contains(lower, "unauthorized") {
			res.Status = StatusExpired
		} else {
			res.Status = StatusError
		}
		if cleanStatus != "" {
			res.StatusMessage = cleanStatus
		} else {
			res.StatusMessage = RedactSecrets(statusErr.Error())
		}
	}
	return res, nil
}

// StartLogin runs `agy login --no-browser` for URL+code headless authentication.
func (d *AgyDriver) StartLogin(ctx context.Context, opts LoginStartOptions) (*RunningLogin, error) {
	if !d.Supported() {
		return nil, fmt.Errorf("%w: antigravity backend unsupported", ErrUnsupportedCLI)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultLoginTTL
	}

	var tmpHome string
	var env []string
	var readCaptured func(context.Context) (*CredentialPayload, error)
	if !d.SharedActiveStore() {
		var err error
		tmpHome, err = os.MkdirTemp("", "hydra-agy-login-*")
		if err != nil {
			return nil, fmt.Errorf("create isolated agy login home: %w", err)
		}
		if err := os.Chmod(tmpHome, 0o700); err != nil {
			_ = os.RemoveAll(tmpHome)
			return nil, err
		}
		isoBackend := NewLinuxFileAgyBackend(tmpHome)
		env = d.buildSubprocessEnv("HOME=" + tmpHome)
		readCaptured = isoBackend.ReadActive
	} else {
		env = d.buildSubprocessEnv()
		readCaptured = d.backend.ReadActive
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	cmd := newGroupCommand(d.binary, "login", "--no-browser")
	cmd.Env = env

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		if tmpHome != "" {
			_ = os.RemoveAll(tmpHome)
		}
		return nil, fmt.Errorf("open agy stdin pipe: %w", err)
	}
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		cancel()
		_ = stdinPipe.Close()
		_ = pr.Close()
		_ = pw.Close()
		if tmpHome != "" {
			_ = os.RemoveAll(tmpHome)
		}
		return nil, fmt.Errorf("start agy login --no-browser: %w", err)
	}

	doneCh := make(chan LoginResult, 1)
	var cancelOnce sync.Once
	cancelled := make(chan struct{})
	cancelFn := func() {
		cancelOnce.Do(func() {
			close(cancelled)
			cancel()
			_ = stdinPipe.Close()
		})
	}

	var stdinMu sync.Mutex
	var submittedSecret string
	codeSubmitted := false
	submitFn := func(code string) error {
		trimmed := strings.TrimSpace(code)
		if trimmed == "" {
			return fmt.Errorf("%w: authorization code is required", ErrInvalidInput)
		}
		if strings.ContainsAny(trimmed, "\r\n\x00") {
			return fmt.Errorf("%w: authorization code must not contain newlines or control characters", ErrInvalidInput)
		}
		stdinMu.Lock()
		defer stdinMu.Unlock()
		if codeSubmitted {
			return fmt.Errorf("%w: authorization code already submitted", ErrConflict)
		}
		submittedSecret = trimmed
		if _, err := io.WriteString(stdinPipe, trimmed+"\n"); err != nil {
			return fmt.Errorf("failed to submit authorization code to agy")
		}
		codeSubmitted = true
		_ = stdinPipe.Close()
		return nil
	}

	var parseWG sync.WaitGroup
	var lastMsgMu sync.Mutex
	var lastLine string
	parseWG.Add(1)
	go func() {
		defer parseWG.Done()
		defer pr.Close()
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 4096), 64*1024)
		var authURL string
		for scanner.Scan() {
			clean := strings.TrimSpace(stripANSI(scanner.Text()))
			if clean == "" {
				continue
			}
			lastMsgMu.Lock()
			lastLine = clean
			lastMsgMu.Unlock()

			if authURL == "" {
				if m := reHTTPSURL.FindString(clean); m != "" {
					authURL = strings.TrimRight(m, ".,;:")
					if opts.OnUpdate != nil {
						opts.OnUpdate(LoginUpdate{
							State:          LoginStateAwaitingUser,
							AuthURL:        authURL,
							NeedsCodeInput: true,
							Message:        "Open the authorization URL, sign in, and paste the resulting code or callback URL.",
						})
					}
				}
			}
		}
	}()

	go func() {
		if tmpHome != "" {
			defer os.RemoveAll(tmpHome)
		}
		defer cancel()

		waitDone := make(chan error, 1)
		go func() {
			err := cmd.Wait()
			_ = pw.Close()
			_ = stdinPipe.Close()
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
			doneCh <- LoginResult{State: LoginStateExpired, Message: "Login flow timed out"}
			return
		}

		stdinMu.Lock()
		secret := submittedSecret
		stdinMu.Unlock()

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
				Message: RedactSecrets(msg, secret),
			}
			return
		}

		captured, rErr := readCaptured(context.Background())
		if rErr != nil || captured == nil || len(bytes.TrimSpace(captured.Data)) == 0 {
			doneCh <- LoginResult{
				State:   LoginStateFailed,
				Err:     fmt.Errorf("agy login completed but no credential was captured"),
				Message: "Antigravity login finished without producing credentials",
			}
			return
		}
		doneCh <- LoginResult{
			State:   LoginStateSucceeded,
			Payload: captured,
			Message: "Antigravity login succeeded",
		}
	}()

	return &RunningLogin{
		Mode:           LoginModeURLCode,
		NeedsCodeInput: true,
		SubmitCode:     submitFn,
		Cancel:         cancelFn,
		Done:           doneCh,
	}, nil
}
