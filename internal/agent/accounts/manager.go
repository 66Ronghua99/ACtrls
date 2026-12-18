package accounts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	loginFlowRetainDuration = 15 * time.Minute
	eventEmitTimeout        = 5 * time.Second
)

// ManagerOptions configures an accounts Manager.
type ManagerOptions struct {
	MachineID        string
	VaultDir         string
	Config           config.EffectiveAccountsConfig
	CLIPolicies      map[string]config.CLIPolicy
	ProxyEnvProvider func() []string
	RecycleIdle      func(ctx context.Context, cli string) (bool, int)
	HasActiveTurns   func(cli string) bool
	IsCLIAllowed     func(cli string) bool
	IsReadOnly       func() bool
	EmitEvent        func(ctx context.Context, action string, payload any) error
	Drivers          map[string]CLIDriver // optional override for testing
	LoginTTL         time.Duration        // optional override for testing
	KeepAliveTick    time.Duration        // optional override for testing
	Now              func() time.Time     // optional override for testing
}

type loginFlowSession struct {
	view              protocol.CLILoginFlowView
	targetAccountID   string
	activateOnSuccess bool
	running           *RunningLogin
	prevActivePayload *CredentialPayload
	finishedAt        time.Time
}

// Manager coordinates multi-account vault storage, serialized per-CLI operations,
// headless login flows, idle runtime recycling, and low-frequency background keep-alive.
type Manager struct {
	machineID      string
	vault          *Vault
	cfg            config.EffectiveAccountsConfig
	drivers        map[string]CLIDriver
	cliOrder       []string
	cliMu          map[string]*sync.Mutex
	recycleIdle    func(ctx context.Context, cli string) (bool, int)
	hasActiveTurns func(cli string) bool
	isCLIAllowed   func(cli string) bool
	isReadOnly     func() bool
	emitEvent      func(ctx context.Context, action string, payload any) error
	loginTTL       time.Duration
	keepAliveTick  time.Duration
	now            func() time.Time

	flowMu          sync.Mutex
	stopped         bool
	flows           map[string]*loginFlowSession
	activeFlowByCLI map[string]string

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	bgWG      sync.WaitGroup
}

// NewManager constructs a CLI multi-account Manager for codex and agy.
func NewManager(opts ManagerOptions) *Manager {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	loginTTL := opts.LoginTTL
	if loginTTL <= 0 {
		loginTTL = DefaultLoginTTL
	}
	keepAliveTick := opts.KeepAliveTick
	if keepAliveTick <= 0 && opts.Config.KeepAliveIntervalSec > 0 {
		keepAliveTick = time.Duration(opts.Config.KeepAliveIntervalSec) * time.Second
	}

	drivers := make(map[string]CLIDriver, 2)
	if len(opts.Drivers) > 0 {
		for k, d := range opts.Drivers {
			if d != nil {
				drivers[k] = d
			}
		}
	} else {
		codexBin := ""
		agyBin := ""
		if p, ok := opts.CLIPolicies[CLICodex]; ok {
			codexBin = p.BinaryPath
		}
		if p, ok := opts.CLIPolicies[CLIAgy]; ok {
			agyBin = p.BinaryPath
		}
		drivers[CLICodex] = NewCodexDriver(CodexDriverOptions{
			Binary:           codexBin,
			ProxyEnvProvider: opts.ProxyEnvProvider,
			Now:              nowFn,
		})
		drivers[CLIAgy] = NewAgyDriver(AgyDriverOptions{
			Binary:           agyBin,
			ProxyEnvProvider: opts.ProxyEnvProvider,
			Now:              nowFn,
		})
	}

	cliOrder := []string{CLICodex, CLIAgy}
	cliMu := make(map[string]*sync.Mutex, len(cliOrder))
	for _, cli := range cliOrder {
		cliMu[cli] = &sync.Mutex{}
	}

	return &Manager{
		machineID:       strings.TrimSpace(opts.MachineID),
		vault:           NewVault(opts.VaultDir),
		cfg:             opts.Config,
		drivers:         drivers,
		cliOrder:        cliOrder,
		cliMu:           cliMu,
		recycleIdle:     opts.RecycleIdle,
		hasActiveTurns:  opts.HasActiveTurns,
		isCLIAllowed:    opts.IsCLIAllowed,
		isReadOnly:      opts.IsReadOnly,
		emitEvent:       opts.EmitEvent,
		loginTTL:        loginTTL,
		keepAliveTick:   keepAliveTick,
		now:             nowFn,
		flows:           make(map[string]*loginFlowSession),
		activeFlowByCLI: make(map[string]string),
		stopCh:          make(chan struct{}),
	}
}

// Start launches the background keep-alive scheduler loop until ctx is cancelled or Stop is called.
func (m *Manager) Start(ctx context.Context) {
	if !m.cfg.Enabled || m.keepAliveTick <= 0 {
		return
	}
	m.startOnce.Do(func() {
		m.flowMu.Lock()
		if m.stopped {
			m.flowMu.Unlock()
			return
		}
		m.bgWG.Add(1)
		m.flowMu.Unlock()
		go func() {
			defer m.bgWG.Done()
			ticker := time.NewTicker(m.keepAliveTick)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-m.stopCh:
					return
				case <-ticker.C:
					m.runKeepAlivePass(ctx)
					m.pruneExpiredFlows()
				}
			}
		}()
	})
}

// Stop cancels all in-progress login flows and stops the background keep-alive loop.
func (m *Manager) Stop() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
		m.flowMu.Lock()
		m.stopped = true
		now := m.now()
		nowUnix := now.Unix()
		cancels := make([]func(), 0, len(m.activeFlowByCLI))
		for _, flowID := range m.activeFlowByCLI {
			if sess, ok := m.flows[flowID]; ok {
				if !isTerminalLoginState(sess.view.State) {
					sess.view.State = LoginStateCancelled
					sess.view.NeedsCodeInput = false
					sess.view.Message = "Login cancelled"
					sess.view.UpdatedAt = nowUnix
					sess.finishedAt = now
				}
				if sess.running != nil && sess.running.Cancel != nil {
					cancels = append(cancels, sess.running.Cancel)
				}
			}
		}
		m.flowMu.Unlock()
		for _, fn := range cancels {
			fn()
		}
		m.bgWG.Wait()
	})
}

func (m *Manager) cliAllowed(cli string) bool {
	if m.isCLIAllowed == nil {
		return true
	}
	return m.isCLIAllowed(cli)
}

func (m *Manager) readOnly() bool {
	if m.isReadOnly == nil {
		return false
	}
	return m.isReadOnly()
}

func (m *Manager) driverFor(cli string) (CLIDriver, *sync.Mutex, error) {
	cli = strings.TrimSpace(cli)
	if err := ValidateCLI(cli); err != nil {
		return nil, nil, err
	}
	if !m.cliAllowed(cli) {
		return nil, nil, fmt.Errorf("%w: %s is not enabled", ErrUnsupportedCLI, cli)
	}
	drv, ok := m.drivers[cli]
	if !ok || drv == nil {
		return nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedCLI, cli)
	}
	mu := m.cliMu[cli]
	if mu == nil {
		return nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedCLI, cli)
	}
	return drv, mu, nil
}

func restoreSharedActive(drv CLIDriver, prev *CredentialPayload) {
	if !drv.SharedActiveStore() {
		return
	}
	if prev != nil {
		if rErr := drv.WriteActive(context.Background(), *prev); rErr != nil {
			log.Printf("accounts: restore previous macOS Keychain account for %s failed: %v", drv.CLI(), RedactSecrets(rErr.Error()))
		}
		return
	}
	if cErr := drv.ClearActive(context.Background()); cErr != nil {
		log.Printf("accounts: clear macOS Keychain account for %s failed: %v", drv.CLI(), RedactSecrets(cErr.Error()))
	}
}

func (m *Manager) hasActiveLoginForCLI(cli string) bool {
	m.flowMu.Lock()
	defer m.flowMu.Unlock()
	_, ok := m.activeFlowByCLI[cli]
	return ok
}

func (m *Manager) activeLoginViewForCLI(cli string) *protocol.CLILoginFlowView {
	m.flowMu.Lock()
	defer m.flowMu.Unlock()
	flowID, ok := m.activeFlowByCLI[cli]
	if !ok {
		return nil
	}
	sess, ok := m.flows[flowID]
	if !ok {
		return nil
	}
	cp := sess.view
	return &cp
}

func (m *Manager) buildSummariesLocked(cli string, activeID string) ([]protocol.CLIAccountSummary, error) {
	metas, err := m.vault.ListAccounts(cli)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.CLIAccountSummary, 0, len(metas))
	for _, meta := range metas {
		out = append(out, meta.ToSummary(meta.AccountID == activeID))
	}
	return out, nil
}

func (m *Manager) emitAccountUpdated(cli, activeID string, summaries []protocol.CLIAccountSummary) {
	if m.emitEvent == nil {
		return
	}
	evCtx, cancel := context.WithTimeout(context.Background(), eventEmitTimeout)
	defer cancel()
	_ = m.emitEvent(evCtx, protocol.EventCLIAccountUpdated, protocol.CLIAccountUpdatedEvent{
		MachineID:       m.machineID,
		CLI:             cli,
		ActiveAccountID: activeID,
		Accounts:        summaries,
	})
}

func (m *Manager) emitLoginUpdated(view protocol.CLILoginFlowView) {
	if m.emitEvent == nil {
		return
	}
	evCtx, cancel := context.WithTimeout(context.Background(), eventEmitTimeout)
	defer cancel()
	_ = m.emitEvent(evCtx, protocol.EventCLILoginUpdated, protocol.CLILoginUpdatedEvent{
		MachineID: m.machineID,
		Flow:      view,
	})
}

// List returns the redacted account inventory for all supported CLIs or a specific CLI.
func (m *Manager) List(ctx context.Context, cliFilter string) (*protocol.ListCLIAccountsResponse, error) {
	cliFilter = strings.TrimSpace(cliFilter)
	var targetCLIs []string
	if cliFilter != "" {
		if _, _, err := m.driverFor(cliFilter); err != nil {
			return nil, err
		}
		targetCLIs = []string{cliFilter}
	} else {
		targetCLIs = m.cliOrder
	}

	resp := &protocol.ListCLIAccountsResponse{
		MachineID:            m.machineID,
		Enabled:              m.cfg.Enabled,
		AllowRemoteLogin:     m.cfg.AllowRemoteLogin,
		KeepAliveIntervalSec: m.cfg.KeepAliveIntervalSec,
		CLIs:                 []protocol.CLIAccountCLIStatus{},
	}
	if !m.cfg.Enabled {
		return resp, nil
	}

	resp.CLIs = make([]protocol.CLIAccountCLIStatus, 0, len(targetCLIs))
	for _, cli := range targetCLIs {
		drv, mu, err := m.driverFor(cli)
		if err != nil {
			if cliFilter != "" {
				return nil, err
			}
			continue
		}
		mu.Lock()
		var state CLIState
		// Do not mutate the vault or read credentials/Keychain in read-only mode,
		// and do not sync from a shared Keychain while a login flow is mid-flight.
		if !m.readOnly() && (!drv.SharedActiveStore() || !m.hasActiveLoginForCLI(cli)) {
			st, syncErr := m.vault.SyncActiveToVault(ctx, drv, m.cfg.DefaultKeepAlive, m.now())
			if syncErr == nil {
				state = st
			} else {
				state, _ = m.vault.LoadState(cli)
			}
		} else {
			state, _ = m.vault.LoadState(cli)
		}
		summaries, _ := m.buildSummariesLocked(cli, state.ActiveAccountID)
		warning := drv.Warning(ctx)
		mu.Unlock()

		resp.CLIs = append(resp.CLIs, protocol.CLIAccountCLIStatus{
			CLI:             cli,
			Supported:       drv.Supported(),
			StorageBackend:  drv.StorageBackend(),
			Warning:         warning,
			ActiveAccountID: state.ActiveAccountID,
			Accounts:        summaries,
			ActiveLoginFlow: m.activeLoginViewForCLI(cli),
		})
	}
	return resp, nil
}

// StartLogin initiates a headless remote login flow for codex or agy.
func (m *Manager) StartLogin(ctx context.Context, req protocol.StartCLILoginRequest) (*protocol.StartCLILoginResponse, error) {
	if !m.cfg.Enabled {
		return nil, ErrDisabled
	}
	if !m.cfg.AllowRemoteLogin {
		return nil, ErrRemoteLoginDisabled
	}
	drv, mu, err := m.driverFor(req.CLI)
	if err != nil {
		return nil, err
	}
	if !drv.Supported() {
		return nil, fmt.Errorf("%w: %s is not supported on this OS", ErrUnsupportedCLI, req.CLI)
	}

	label := strings.TrimSpace(req.Label)
	if label != "" {
		validated, lErr := ValidateLabel(label)
		if lErr != nil {
			return nil, lErr
		}
		label = validated
	}
	targetAccountID := strings.TrimSpace(req.AccountID)
	if targetAccountID != "" {
		if err := ValidateAccountID(targetAccountID); err != nil {
			return nil, err
		}
	}

	mu.Lock()
	m.flowMu.Lock()
	if m.stopped {
		m.flowMu.Unlock()
		mu.Unlock()
		return nil, fmt.Errorf("%w: account manager is stopped", ErrDisabled)
	}
	if _, exists := m.activeFlowByCLI[req.CLI]; exists {
		m.flowMu.Unlock()
		mu.Unlock()
		return nil, fmt.Errorf("%w: a login flow is already in progress for %s", ErrConflict, req.CLI)
	}
	m.flowMu.Unlock()

	if targetAccountID != "" {
		existingMeta, mErr := m.vault.LoadMetadata(req.CLI, targetAccountID)
		if mErr != nil {
			mu.Unlock()
			return nil, mErr
		}
		if label == "" {
			label = existingMeta.Label
		}
	}

	var prevActivePayload *CredentialPayload
	if drv.SharedActiveStore() {
		// Backfill active macOS Keychain credential before login so it can be restored
		// if activate_on_success is false or login fails/cancels.
		st, _ := m.vault.SyncActiveToVault(ctx, drv, m.cfg.DefaultKeepAlive, m.now())
		if st.ActiveAccountID != "" {
			if _, p, lErr := m.vault.LoadAccount(req.CLI, st.ActiveAccountID); lErr == nil && p != nil {
				cp := CredentialPayload{Format: p.Format, Data: append([]byte(nil), p.Data...)}
				prevActivePayload = &cp
			}
		} else if p, rErr := drv.ReadActive(ctx); rErr == nil && p != nil {
			cp := CredentialPayload{Format: p.Format, Data: append([]byte(nil), p.Data...)}
			prevActivePayload = &cp
		}
	}

	flowID := generateFlowID()
	now := m.now()
	nowUnix := now.Unix()
	mode := LoginModeDeviceAuth
	needsCode := false
	if req.CLI == CLIAgy {
		mode = LoginModeURLCode
		needsCode = true
	}

	initialView := protocol.CLILoginFlowView{
		FlowID:         flowID,
		CLI:            req.CLI,
		Label:          label,
		Mode:           mode,
		State:          LoginStateStarting,
		NeedsCodeInput: needsCode,
		AccountID:      targetAccountID,
		CreatedAt:      nowUnix,
		ExpiresAt:      now.Add(m.loginTTL).Unix(),
		UpdatedAt:      nowUnix,
	}

	sess := &loginFlowSession{
		view:              initialView,
		targetAccountID:   targetAccountID,
		activateOnSuccess: req.ActivateOnSuccess,
		prevActivePayload: prevActivePayload,
	}

	// Register activeFlowByCLI while still holding mu (strict mu -> flowMu order)
	// so concurrent Switch/Refresh/Delete/keep-alive cannot interleave on shared Keychain.
	m.flowMu.Lock()
	if m.stopped {
		m.flowMu.Unlock()
		mu.Unlock()
		return nil, fmt.Errorf("%w: account manager is stopped", ErrDisabled)
	}
	if _, exists := m.activeFlowByCLI[req.CLI]; exists {
		m.flowMu.Unlock()
		mu.Unlock()
		return nil, fmt.Errorf("%w: a login flow is already in progress for %s", ErrConflict, req.CLI)
	}
	m.flows[flowID] = sess
	m.activeFlowByCLI[req.CLI] = flowID
	m.flowMu.Unlock()
	mu.Unlock()

	running, err := drv.StartLogin(context.Background(), LoginStartOptions{
		Timeout: m.loginTTL,
		OnUpdate: func(upd LoginUpdate) {
			m.flowMu.Lock()
			s, ok := m.flows[flowID]
			if !ok || isTerminalLoginState(s.view.State) {
				m.flowMu.Unlock()
				return
			}
			if upd.State != "" {
				s.view.State = upd.State
			}
			if upd.AuthURL != "" {
				s.view.AuthURL = upd.AuthURL
			}
			if upd.UserCode != "" {
				s.view.UserCode = upd.UserCode
			}
			s.view.NeedsCodeInput = upd.NeedsCodeInput
			if upd.Message != "" {
				s.view.Message = RedactSecrets(upd.Message)
			}
			s.view.UpdatedAt = m.now().Unix()
			viewCopy := s.view
			m.flowMu.Unlock()
			m.emitLoginUpdated(viewCopy)
		},
	})
	if err != nil {
		m.flowMu.Lock()
		if m.activeFlowByCLI[req.CLI] == flowID {
			delete(m.activeFlowByCLI, req.CLI)
		}
		delete(m.flows, flowID)
		m.flowMu.Unlock()
		return nil, fmt.Errorf("start %s login: %s", req.CLI, RedactSecrets(err.Error()))
	}

	m.flowMu.Lock()
	if m.stopped || isTerminalLoginState(sess.view.State) {
		wasStopped := m.stopped
		m.flowMu.Unlock()

		if running.Cancel != nil {
			running.Cancel()
		}
		if running.Done != nil {
			<-running.Done
		}
		if drv.SharedActiveStore() {
			mu.Lock()
			restoreSharedActive(drv, prevActivePayload)
			mu.Unlock()
		}
		m.flowMu.Lock()
		if m.activeFlowByCLI[req.CLI] == flowID {
			delete(m.activeFlowByCLI, req.CLI)
		}
		m.flowMu.Unlock()
		if wasStopped {
			return nil, fmt.Errorf("%w: account manager is stopped", ErrDisabled)
		}
		return nil, fmt.Errorf("%w: login flow was cancelled", ErrConflict)
	}
	sess.running = running
	sess.view.Mode = running.Mode
	sess.view.NeedsCodeInput = running.NeedsCodeInput
	viewSnapshot := sess.view
	// Add to bgWG while holding flowMu so Stop() (which sets stopped=true under flowMu
	// before calling bgWG.Wait()) can never race with bgWG.Add(1).
	m.bgWG.Add(1)
	m.flowMu.Unlock()

	m.emitLoginUpdated(viewSnapshot)

	go func() {
		defer m.bgWG.Done()
		m.awaitLoginCompletion(flowID, req.CLI, drv, mu, running)
	}()

	return &protocol.StartCLILoginResponse{Flow: viewSnapshot}, nil
}

func (m *Manager) awaitLoginCompletion(flowID, cli string, drv CLIDriver, mu *sync.Mutex, running *RunningLogin) {
	res := <-running.Done

	var (
		finalView       protocol.CLILoginFlowView
		emitAccounts    bool
		activeID        string
		summaries       []protocol.CLIAccountSummary
		prevPayload     *CredentialPayload
		targetAccountID string
		activateOnSucc  bool
		label           string
	)

	m.flowMu.Lock()
	sess, ok := m.flows[flowID]
	alreadyTerminal := !ok || isTerminalLoginState(sess.view.State)
	if ok {
		prevPayload = sess.prevActivePayload
		targetAccountID = sess.targetAccountID
		activateOnSucc = sess.activateOnSuccess
		label = sess.view.Label
	}
	m.flowMu.Unlock()

	if alreadyTerminal {
		res.State = LoginStateCancelled
		res.Payload = nil
	}

	restored := false
	if res.State == LoginStateSucceeded && res.Payload != nil {
		mu.Lock()
		// Re-check under flowMu (strict mu -> flowMu order) so a concurrent CancelLogin
		// or ModeReadOnly transition cannot race with credential save/activation.
		m.flowMu.Lock()
		sCheck, existsCheck := m.flows[flowID]
		cancelledNow := !existsCheck || isTerminalLoginState(sCheck.view.State)
		m.flowMu.Unlock()
		readOnlyNow := m.readOnly()
		if cancelledNow || readOnlyNow {
			restoreSharedActive(drv, prevPayload)
			restored = true
			mu.Unlock()
			res.State = LoginStateCancelled
			if readOnlyNow && !cancelledNow {
				res.Message = "Login aborted: machine switched to read-only mode"
			}
			res.Payload = nil
		}
	}

	if res.State == LoginStateSucceeded && res.Payload != nil {
		nowUnix := m.now().Unix()
		extracted := drv.ExtractMetadata(*res.Payload)
		state, _ := m.vault.LoadState(cli)
		existing, _ := m.vault.ListAccounts(cli)

		var meta AccountMetadata
		if targetAccountID != "" {
			if loaded, err := m.vault.LoadMetadata(cli, targetAccountID); err == nil {
				meta = loaded
			}
		}
		if meta.AccountID == "" && extracted.Email != "" {
			for _, a := range existing {
				if a.Email != "" && strings.EqualFold(a.Email, extracted.Email) {
					meta = a
					break
				}
			}
		}
		if meta.AccountID == "" {
			meta.AccountID = GenerateAccountID()
			meta.CLI = cli
			meta.KeepAliveEnabled = m.cfg.DefaultKeepAlive
			meta.CreatedAt = nowUnix
		}
		if label != "" {
			meta.Label = label
		} else if meta.Label == "" {
			meta.Label = deriveDefaultLabel(cli, extracted.Email, len(existing))
		}
		if extracted.Email != "" {
			meta.Email = extracted.Email
		}
		if extracted.Tier != "" {
			meta.Tier = extracted.Tier
		}
		if extracted.AuthMethod != "" {
			meta.AuthMethod = extracted.AuthMethod
		}
		if extracted.ExpiresAt > 0 {
			meta.ExpiresAt = extracted.ExpiresAt
		}
		meta.StorageFormat = res.Payload.Format
		meta.Status = StatusValid
		meta.StatusMessage = ""
		meta.LastCheckedAt = nowUnix
		meta.LastRefreshedAt = nowUnix
		meta.UpdatedAt = nowUnix

		saveErr := m.vault.SaveAccount(cli, meta, res.Payload)
		if saveErr != nil {
			restoreSharedActive(drv, prevPayload)
			restored = true
			mu.Unlock()
			res.State = LoginStateFailed
			res.Message = RedactSecrets("failed to save account: " + saveErr.Error())
		} else {
			shouldActivate := activateOnSucc || state.ActiveAccountID == "" || state.ActiveAccountID == meta.AccountID
			if shouldActivate {
				if !drv.SharedActiveStore() {
					if wErr := drv.WriteActive(context.Background(), *res.Payload); wErr != nil {
						log.Printf("accounts: write active %s after login failed: %v", cli, RedactSecrets(wErr.Error()))
					}
				}
				state.ActiveAccountID = meta.AccountID
				state.UpdatedAt = nowUnix
				_ = m.vault.SaveState(cli, state)
			} else if drv.SharedActiveStore() {
				// Restore previously active account (or clear if none) in shared macOS Keychain.
				restoreSharedActive(drv, prevPayload)
			}

			activeID = state.ActiveAccountID
			summaries, _ = m.buildSummariesLocked(cli, activeID)
			emitAccounts = true
			mu.Unlock()

			if shouldActivate && m.recycleIdle != nil {
				_, _ = m.recycleIdle(context.Background(), cli)
			}

			m.flowMu.Lock()
			if s, exists := m.flows[flowID]; exists {
				if !isTerminalLoginState(s.view.State) {
					s.view.State = LoginStateSucceeded
					s.view.AccountID = meta.AccountID
					s.view.NeedsCodeInput = false
					s.view.Message = "Login succeeded"
					s.view.UpdatedAt = nowUnix
				}
				s.finishedAt = m.now()
				finalView = s.view
				if m.activeFlowByCLI[cli] == flowID {
					delete(m.activeFlowByCLI, cli)
				}
			}
			m.flowMu.Unlock()
		}
	}

	if res.State != LoginStateSucceeded {
		if drv.SharedActiveStore() && !restored {
			mu.Lock()
			restoreSharedActive(drv, prevPayload)
			mu.Unlock()
		}
		nowUnix := m.now().Unix()
		m.flowMu.Lock()
		if s, exists := m.flows[flowID]; exists {
			if !isTerminalLoginState(s.view.State) {
				s.view.State = res.State
				if s.view.State == "" {
					s.view.State = LoginStateFailed
				}
				s.view.NeedsCodeInput = false
				s.view.Message = RedactSecrets(res.Message)
				s.view.UpdatedAt = nowUnix
			}
			s.finishedAt = m.now()
			finalView = s.view
			if m.activeFlowByCLI[cli] == flowID {
				delete(m.activeFlowByCLI, cli)
			}
		}
		m.flowMu.Unlock()
	}

	if finalView.FlowID != "" {
		m.emitLoginUpdated(finalView)
	}
	if emitAccounts {
		m.emitAccountUpdated(cli, activeID, summaries)
	}
}

// SubmitLoginCode delivers a user-provided OAuth code or callback URL to a running login flow.
func (m *Manager) SubmitLoginCode(_ context.Context, req protocol.SubmitCLILoginCodeRequest) (*protocol.SubmitCLILoginCodeResponse, error) {
	if !m.cfg.Enabled {
		return nil, ErrDisabled
	}
	flowID := strings.TrimSpace(req.FlowID)
	if flowID == "" {
		return nil, fmt.Errorf("%w: flow_id is required", ErrInvalidInput)
	}

	m.flowMu.Lock()
	sess, ok := m.flows[flowID]
	if !ok {
		m.flowMu.Unlock()
		return nil, fmt.Errorf("%w: login flow %s", ErrNotFound, flowID)
	}
	if isTerminalLoginState(sess.view.State) {
		m.flowMu.Unlock()
		return nil, fmt.Errorf("%w: login flow already finished (%s)", ErrConflict, sess.view.State)
	}
	if sess.running == nil || sess.running.SubmitCode == nil {
		m.flowMu.Unlock()
		return nil, fmt.Errorf("%w: login flow does not accept code input", ErrInvalidInput)
	}
	submitFn := sess.running.SubmitCode
	m.flowMu.Unlock()

	if err := submitFn(req.Code); err != nil {
		return nil, err
	}

	m.flowMu.Lock()
	if s, exists := m.flows[flowID]; exists && !isTerminalLoginState(s.view.State) {
		s.view.State = LoginStateVerifying
		s.view.NeedsCodeInput = false
		s.view.Message = "Verifying authorization code..."
		s.view.UpdatedAt = m.now().Unix()
	}
	viewCopy := sess.view
	m.flowMu.Unlock()

	m.emitLoginUpdated(viewCopy)
	return &protocol.SubmitCLILoginCodeResponse{Flow: viewCopy}, nil
}

// CancelLogin cancels an active login flow and kills its subprocess group.
func (m *Manager) CancelLogin(_ context.Context, req protocol.CancelCLILoginRequest) (*protocol.CancelCLILoginResponse, error) {
	flowID := strings.TrimSpace(req.FlowID)
	if flowID == "" {
		return nil, fmt.Errorf("%w: flow_id is required", ErrInvalidInput)
	}

	m.flowMu.Lock()
	sess, ok := m.flows[flowID]
	if !ok {
		m.flowMu.Unlock()
		return nil, fmt.Errorf("%w: login flow %s", ErrNotFound, flowID)
	}
	var cancelFn func()
	if !isTerminalLoginState(sess.view.State) {
		sess.view.State = LoginStateCancelled
		sess.view.NeedsCodeInput = false
		sess.view.Message = "Login cancelled"
		sess.view.UpdatedAt = m.now().Unix()
		sess.finishedAt = m.now()
		if sess.running != nil {
			cancelFn = sess.running.Cancel
		}
		// Do not delete activeFlowByCLI here: StartLogin (when running == nil) or
		// awaitLoginCompletion (when running != nil) clears it only after the subprocess
		// exits and shared Keychain state is restored.
	}
	viewCopy := sess.view
	m.flowMu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	m.emitLoginUpdated(viewCopy)
	return &protocol.CancelCLILoginResponse{Flow: viewCopy}, nil
}

// GetLoginStatus returns the latest state of a login flow.
func (m *Manager) GetLoginStatus(_ context.Context, req protocol.GetCLILoginStatusRequest) (*protocol.GetCLILoginStatusResponse, error) {
	flowID := strings.TrimSpace(req.FlowID)
	if flowID == "" {
		return nil, fmt.Errorf("%w: flow_id is required", ErrInvalidInput)
	}
	m.flowMu.Lock()
	sess, ok := m.flows[flowID]
	if !ok {
		m.flowMu.Unlock()
		return nil, fmt.Errorf("%w: login flow %s", ErrNotFound, flowID)
	}
	viewCopy := sess.view
	m.flowMu.Unlock()
	return &protocol.GetCLILoginStatusResponse{Flow: viewCopy}, nil
}

// Switch backfills the outgoing active account, activates target account_id, and
// recycles idle native runtime drivers (deferring if turns are active).
func (m *Manager) Switch(ctx context.Context, req protocol.SwitchCLIAccountRequest) (*protocol.SwitchCLIAccountResponse, error) {
	if !m.cfg.Enabled {
		return nil, ErrDisabled
	}
	drv, mu, err := m.driverFor(req.CLI)
	if err != nil {
		return nil, err
	}
	if !drv.Supported() {
		return nil, fmt.Errorf("%w: %s is not supported on this OS", ErrUnsupportedCLI, req.CLI)
	}
	accountID := strings.TrimSpace(req.AccountID)
	if err := ValidateAccountID(accountID); err != nil {
		return nil, err
	}
	mu.Lock()
	if drv.SharedActiveStore() && m.hasActiveLoginForCLI(req.CLI) {
		mu.Unlock()
		return nil, fmt.Errorf("%w: cannot switch %s account while a login flow is in progress", ErrConflict, req.CLI)
	}
	// ActiveBackfill: save any rotated tokens from the outgoing active account before switching.
	_, _ = m.vault.SyncActiveToVault(ctx, drv, m.cfg.DefaultKeepAlive, m.now())

	meta, payload, err := m.vault.LoadAccount(req.CLI, accountID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if err := drv.WriteActive(ctx, *payload); err != nil {
		mu.Unlock()
		return nil, fmt.Errorf("activate %s account: %s", req.CLI, RedactSecrets(err.Error()))
	}

	nowUnix := m.now().Unix()
	state := CLIState{
		ActiveAccountID: meta.AccountID,
		UpdatedAt:       nowUnix,
	}
	if err := m.vault.SaveState(req.CLI, state); err != nil {
		mu.Unlock()
		return nil, err
	}
	summaries, _ := m.buildSummariesLocked(req.CLI, state.ActiveAccountID)
	summary := meta.ToSummary(true)
	mu.Unlock()

	var recycled bool
	var activeTurns int
	if m.recycleIdle != nil {
		recycled, activeTurns = m.recycleIdle(ctx, req.CLI)
	}
	deferred := !recycled && activeTurns > 0
	notice := ""
	if deferred {
		notice = fmt.Sprintf("Account switched; %d active %s turn(s) are still running, so the new account will apply once idle.", activeTurns, req.CLI)
	}

	m.emitAccountUpdated(req.CLI, state.ActiveAccountID, summaries)
	return &protocol.SwitchCLIAccountResponse{
		OK:                true,
		Account:           summary,
		RuntimeRecycled:   recycled,
		DeferredUntilIdle: deferred,
		ActiveTurns:       activeTurns,
		Notice:            notice,
	}, nil
}

// Refresh probes and refreshes one account (or all accounts for a CLI), capturing rotated
// tokens and quota snapshots.
func (m *Manager) Refresh(ctx context.Context, req protocol.RefreshCLIAccountRequest) (*protocol.RefreshCLIAccountResponse, error) {
	if !m.cfg.Enabled {
		return nil, ErrDisabled
	}
	drv, mu, err := m.driverFor(req.CLI)
	if err != nil {
		return nil, err
	}
	if !drv.Supported() {
		return nil, fmt.Errorf("%w: %s is not supported on this OS", ErrUnsupportedCLI, req.CLI)
	}
	targetID := strings.TrimSpace(req.AccountID)
	if targetID != "" {
		if err := ValidateAccountID(targetID); err != nil {
			return nil, err
		}
	}
	mu.Lock()
	if drv.SharedActiveStore() && m.hasActiveLoginForCLI(req.CLI) {
		mu.Unlock()
		return nil, fmt.Errorf("%w: cannot refresh %s while a login flow is in progress", ErrConflict, req.CLI)
	}
	state, _ := m.vault.SyncActiveToVault(ctx, drv, m.cfg.DefaultKeepAlive, m.now())
	allAccounts, err := m.vault.ListAccounts(req.CLI)
	if err != nil {
		mu.Unlock()
		return nil, err
	}

	var targets []AccountMetadata
	if targetID != "" {
		found := false
		for _, a := range allAccounts {
			if a.AccountID == targetID {
				targets = append(targets, a)
				found = true
				break
			}
		}
		if !found {
			mu.Unlock()
			return nil, fmt.Errorf("%w: account %s", ErrNotFound, targetID)
		}
	} else {
		targets = allAccounts
	}

	var origActivePayload *CredentialPayload
	if drv.SharedActiveStore() && state.ActiveAccountID != "" {
		if _, p, lErr := m.vault.LoadAccount(req.CLI, state.ActiveAccountID); lErr == nil && p != nil {
			cp := CredentialPayload{Format: p.Format, Data: append([]byte(nil), p.Data...)}
			origActivePayload = &cp
		}
	}

	for _, meta := range targets {
		isActive := meta.AccountID == state.ActiveAccountID
		m.probeOneLocked(ctx, drv, meta, isActive, &origActivePayload)
	}

	summaries, _ := m.buildSummariesLocked(req.CLI, state.ActiveAccountID)
	mu.Unlock()

	m.emitAccountUpdated(req.CLI, state.ActiveAccountID, summaries)
	return &protocol.RefreshCLIAccountResponse{
		OK:       true,
		Accounts: summaries,
	}, nil
}

func (m *Manager) probeOneLocked(ctx context.Context, drv CLIDriver, meta AccountMetadata, isActive bool, origActivePayload **CredentialPayload) {
	cli := drv.CLI()
	_, payload, err := m.vault.LoadAccount(cli, meta.AccountID)
	if err != nil || payload == nil {
		return
	}

	if drv.SharedActiveStore() && !isActive {
		if m.hasActiveTurns != nil && m.hasActiveTurns(cli) {
			meta.StatusMessage = "Deferred refresh while CLI has active turns"
			meta.LastCheckedAt = m.now().Unix()
			meta.UpdatedAt = meta.LastCheckedAt
			_ = m.vault.SaveAccount(cli, meta, nil)
			return
		}
		var restore *CredentialPayload
		if origActivePayload != nil {
			restore = *origActivePayload
		}
		defer restoreSharedActive(drv, restore)
		if wErr := drv.WriteActive(ctx, *payload); wErr != nil {
			meta.Status = StatusError
			meta.StatusMessage = RedactSecrets("failed to stage account for refresh: " + wErr.Error())
			meta.LastCheckedAt = m.now().Unix()
			meta.UpdatedAt = meta.LastCheckedAt
			_ = m.vault.SaveAccount(cli, meta, nil)
			return
		}
	}

	res, probeErr := drv.ProbeAndRefresh(ctx, *payload, isActive)
	nowUnix := m.now().Unix()
	meta.LastCheckedAt = nowUnix
	meta.UpdatedAt = nowUnix

	if probeErr != nil {
		meta.Status = StatusError
		meta.StatusMessage = RedactSecrets(probeErr.Error())
		_ = m.vault.SaveAccount(cli, meta, nil)
		return
	}
	if res == nil {
		return
	}

	if res.Status != "" {
		meta.Status = res.Status
	}
	meta.StatusMessage = RedactSecrets(res.StatusMessage)
	if res.Metadata != nil {
		if res.Metadata.Email != "" {
			meta.Email = res.Metadata.Email
		}
		if res.Metadata.Tier != "" {
			meta.Tier = res.Metadata.Tier
		}
		if res.Metadata.AuthMethod != "" {
			meta.AuthMethod = res.Metadata.AuthMethod
		}
		if res.Metadata.ExpiresAt > 0 {
			meta.ExpiresAt = res.Metadata.ExpiresAt
		}
	}
	if res.Quota != nil {
		meta.Quota = res.Quota
	}
	if res.UpdatedPayload != nil {
		meta.LastRefreshedAt = nowUnix
	}
	_ = m.vault.SaveAccount(cli, meta, res.UpdatedPayload)

	if isActive && res.UpdatedPayload != nil {
		if drv.SharedActiveStore() {
			// Keep origActivePayload updated with the freshly rotated active token so
			// subsequent standby probes in this pass restore the newest credential.
			if origActivePayload != nil {
				cp := CredentialPayload{
					Format: res.UpdatedPayload.Format,
					Data:   append([]byte(nil), res.UpdatedPayload.Data...),
				}
				*origActivePayload = &cp
			}
		} else {
			// On isolated backends, atomically sync the refreshed credential back to the active file.
			_ = drv.WriteActive(ctx, *res.UpdatedPayload)
		}
	}
}

// Update modifies mutable metadata (label, keepalive_enabled) on a managed CLI account.
func (m *Manager) Update(_ context.Context, req protocol.UpdateCLIAccountRequest) (*protocol.UpdateCLIAccountResponse, error) {
	if !m.cfg.Enabled {
		return nil, ErrDisabled
	}
	_, mu, err := m.driverFor(req.CLI)
	if err != nil {
		return nil, err
	}
	accountID := strings.TrimSpace(req.AccountID)
	if err := ValidateAccountID(accountID); err != nil {
		return nil, err
	}
	if req.Label == nil && req.KeepAliveEnabled == nil {
		return nil, fmt.Errorf("%w: at least one field (label or keepalive_enabled) is required", ErrInvalidInput)
	}
	var newLabel string
	if req.Label != nil {
		validated, lErr := ValidateLabel(*req.Label)
		if lErr != nil {
			return nil, lErr
		}
		newLabel = validated
	}

	mu.Lock()
	meta, err := m.vault.LoadMetadata(req.CLI, accountID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	if req.Label != nil {
		meta.Label = newLabel
	}
	if req.KeepAliveEnabled != nil {
		meta.KeepAliveEnabled = *req.KeepAliveEnabled
	}
	meta.UpdatedAt = m.now().Unix()
	if err := m.vault.SaveAccount(req.CLI, meta, nil); err != nil {
		mu.Unlock()
		return nil, err
	}
	state, _ := m.vault.LoadState(req.CLI)
	summaries, _ := m.buildSummariesLocked(req.CLI, state.ActiveAccountID)
	summary := meta.ToSummary(meta.AccountID == state.ActiveAccountID)
	mu.Unlock()

	m.emitAccountUpdated(req.CLI, state.ActiveAccountID, summaries)
	return &protocol.UpdateCLIAccountResponse{
		OK:      true,
		Account: summary,
	}, nil
}

// Delete removes a managed CLI account from the local vault. Deleting the active account
// requires Force=true, which also clears the active CLI credential.
func (m *Manager) Delete(ctx context.Context, req protocol.DeleteCLIAccountRequest) (*protocol.DeleteCLIAccountResponse, error) {
	if !m.cfg.Enabled {
		return nil, ErrDisabled
	}
	drv, mu, err := m.driverFor(req.CLI)
	if err != nil {
		return nil, err
	}
	accountID := strings.TrimSpace(req.AccountID)
	if err := ValidateAccountID(accountID); err != nil {
		return nil, err
	}

	mu.Lock()
	if _, err := m.vault.LoadMetadata(req.CLI, accountID); err != nil {
		mu.Unlock()
		return nil, err
	}
	state, _ := m.vault.LoadState(req.CLI)
	if state.ActiveAccountID == accountID {
		if !req.Force {
			mu.Unlock()
			return nil, ErrActiveAccountDelete
		}
		if drv.SharedActiveStore() && m.hasActiveLoginForCLI(req.CLI) {
			mu.Unlock()
			return nil, fmt.Errorf("%w: cannot delete active %s account while a login flow is in progress", ErrConflict, req.CLI)
		}
		if err := drv.ClearActive(ctx); err != nil {
			mu.Unlock()
			return nil, fmt.Errorf("clear active %s credential: %s", req.CLI, RedactSecrets(err.Error()))
		}
		state.ActiveAccountID = ""
		state.UpdatedAt = m.now().Unix()
		if err := m.vault.SaveState(req.CLI, state); err != nil {
			mu.Unlock()
			return nil, err
		}
	}
	if err := m.vault.DeleteAccount(req.CLI, accountID); err != nil {
		mu.Unlock()
		return nil, err
	}
	summaries, _ := m.buildSummariesLocked(req.CLI, state.ActiveAccountID)
	mu.Unlock()

	m.emitAccountUpdated(req.CLI, state.ActiveAccountID, summaries)
	return &protocol.DeleteCLIAccountResponse{OK: true}, nil
}

func (m *Manager) runKeepAlivePass(ctx context.Context) {
	if m.readOnly() {
		return
	}
	for _, cli := range m.cliOrder {
		if ctx.Err() != nil || m.readOnly() {
			return
		}
		drv, mu, err := m.driverFor(cli)
		if err != nil || !drv.Supported() {
			continue
		}

		mu.Lock()
		if drv.SharedActiveStore() && m.hasActiveLoginForCLI(cli) {
			mu.Unlock()
			continue
		}
		state, _ := m.vault.SyncActiveToVault(ctx, drv, m.cfg.DefaultKeepAlive, m.now())
		allAccounts, err := m.vault.ListAccounts(cli)
		if err != nil || len(allAccounts) == 0 {
			mu.Unlock()
			continue
		}

		var origActivePayload *CredentialPayload
		if drv.SharedActiveStore() && state.ActiveAccountID != "" {
			if _, p, lErr := m.vault.LoadAccount(cli, state.ActiveAccountID); lErr == nil && p != nil {
				cp := CredentialPayload{Format: p.Format, Data: append([]byte(nil), p.Data...)}
				origActivePayload = &cp
			}
		}

		refreshedAny := false
		for _, meta := range allAccounts {
			if ctx.Err() != nil || m.readOnly() {
				break
			}
			if !meta.KeepAliveEnabled {
				continue
			}
			isActive := meta.AccountID == state.ActiveAccountID
			m.probeOneLocked(ctx, drv, meta, isActive, &origActivePayload)
			refreshedAny = true
		}

		var summaries []protocol.CLIAccountSummary
		if refreshedAny {
			summaries, _ = m.buildSummariesLocked(cli, state.ActiveAccountID)
		}
		mu.Unlock()

		if refreshedAny {
			m.emitAccountUpdated(cli, state.ActiveAccountID, summaries)
		}
	}
}

func (m *Manager) pruneExpiredFlows() {
	cutoff := m.now().Add(-loginFlowRetainDuration)
	m.flowMu.Lock()
	defer m.flowMu.Unlock()
	for id, sess := range m.flows {
		if isTerminalLoginState(sess.view.State) && !sess.finishedAt.IsZero() && sess.finishedAt.Before(cutoff) {
			delete(m.flows, id)
		}
	}
}

func isTerminalLoginState(state string) bool {
	switch state {
	case LoginStateSucceeded, LoginStateFailed, LoginStateCancelled, LoginStateExpired:
		return true
	default:
		return false
	}
}

func generateFlowID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("flow-%d", time.Now().UnixNano())
	}
	return "flow-" + hex.EncodeToString(buf[:])
}
