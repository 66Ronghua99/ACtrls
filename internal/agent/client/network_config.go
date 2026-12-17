package client

import (
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/66Ronghua99/Hydra/internal/updater"
)

// NetworkConfigGetter returns the redacted machine network acceleration view.
type NetworkConfigGetter func() protocol.NetworkAccelConfigView

// NetworkConfigSetter validates, persists, hot-applies, and returns the redacted network view.
type NetworkConfigSetter func(req protocol.SetMachineNetworkConfigPayload) (protocol.NetworkAccelConfigView, *protocol.RPCError)

// MachineNetworkManager holds the live machine network acceleration config and
// coordinates credential preservation, validation, atomic persistence, updater
// hot-reload, and runtime proxy env generation.
type MachineNetworkManager struct {
	mu        sync.RWMutex
	hubURL    string
	cfg       updater.NetworkConfig
	source    string
	updatedAt int64
	persist   func(updater.NetworkConfig) error
	onApply   func(updater.NetworkConfig) error
}

// NewMachineNetworkManager constructs a thread-safe machine network config manager.
func NewMachineNetworkManager(
	hubURL string,
	initial updater.NetworkConfig,
	source string,
	persist func(updater.NetworkConfig) error,
	onApply func(updater.NetworkConfig) error,
) *MachineNetworkManager {
	norm := updater.NormalizeNetworkConfig(initial)
	src := strings.TrimSpace(source)
	if src == "" {
		src = "default"
	}
	return &MachineNetworkManager{
		hubURL:  strings.TrimSpace(hubURL),
		cfg:     norm,
		source:  src,
		persist: persist,
		onApply: onApply,
	}
}

// View returns a safe, credential-redacted snapshot of the current network config.
func (m *MachineNetworkManager) View() protocol.NetworkAccelConfigView {
	m.mu.RLock()
	cfg := m.cfg
	source := m.source
	updatedAt := m.updatedAt
	m.mu.RUnlock()
	return buildNetworkConfigView(cfg, source, updatedAt)
}

// RuntimeProxyEnv returns proxy environment variables for newly spawned CLI runtimes.
func (m *MachineNetworkManager) RuntimeProxyEnv() []string {
	m.mu.RLock()
	cfg := m.cfg
	hubURL := m.hubURL
	m.mu.RUnlock()
	return config.BuildRuntimeProxyEnv(cfg, hubURL)
}

// Current returns the normalized live NetworkConfig.
func (m *MachineNetworkManager) Current() updater.NetworkConfig {
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	return cfg
}

// Update validates, resolves PreserveProxyCredentials, persists, and hot-applies a new config.
func (m *MachineNetworkManager) Update(req protocol.SetMachineNetworkConfigPayload) (protocol.NetworkAccelConfigView, *protocol.RPCError) {
	if strings.ContainsAny(req.Mode, "\r\n\x00") ||
		strings.ContainsAny(req.ProxyURL, "\r\n\x00") ||
		strings.ContainsAny(req.MirrorURL, "\r\n\x00") ||
		strings.ContainsAny(req.NoProxy, "\r\n\x00") {
		return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: "network config fields must not contain control characters",
		}
	}

	mode := updater.NetworkMode(strings.TrimSpace(req.Mode))
	switch mode {
	case updater.NetworkModeDirect, updater.NetworkModeProxy, updater.NetworkModeMirror:
	default:
		return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: fmt.Sprintf("invalid network mode %q (must be direct, proxy, or mirror)", req.Mode),
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	existingProxy := strings.TrimSpace(m.cfg.ProxyURL)
	existingMasked, existingHasCreds := updater.RedactProxyURL(existingProxy)
	submittedProxy := strings.TrimSpace(req.ProxyURL)

	resolvedProxy := req.ProxyURL
	if req.PreserveProxyCredentials {
		switch {
		case submittedProxy == "":
			if !existingHasCreds || existingProxy == "" {
				return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "cannot preserve proxy credentials: no existing proxy credentials stored",
				}
			}
			resolvedProxy = existingProxy
		case existingProxy != "" && submittedProxy == existingMasked:
			resolvedProxy = existingProxy
		}
	}

	candidate := updater.NetworkConfig{
		Mode:            updater.NetworkMode(req.Mode),
		ProxyURL:        resolvedProxy,
		MirrorURL:       req.MirrorURL,
		NoProxy:         req.NoProxy,
		ApplyToRuntimes: req.ApplyToRuntimes,
	}
	if err := updater.ValidateNetworkConfig(candidate, false); err != nil {
		return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: redactSecretFromText(err.Error(), resolvedProxy),
		}
	}
	nextCfg := updater.NormalizeNetworkConfig(candidate)

	if m.persist != nil {
		if err := m.persist(nextCfg); err != nil {
			return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
				Code:    protocol.ErrInternal,
				Message: redactSecretFromText(fmt.Sprintf("persist network config: %v", err), resolvedProxy),
			}
		}
	}
	if m.onApply != nil {
		if err := m.onApply(nextCfg); err != nil {
			if m.persist != nil && m.source == "config" {
				_ = m.persist(m.cfg)
			}
			return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
				Code:    protocol.ErrInternal,
				Message: redactSecretFromText(fmt.Sprintf("apply network config: %v", err), resolvedProxy),
			}
		}
	}

	m.cfg = nextCfg
	m.source = "config"
	m.updatedAt = time.Now().Unix()
	return buildNetworkConfigView(m.cfg, m.source, m.updatedAt), nil
}

func buildNetworkConfigView(cfg updater.NetworkConfig, source string, updatedAt int64) protocol.NetworkAccelConfigView {
	norm := updater.NormalizeNetworkConfig(cfg)
	maskedProxy, hasCreds := updater.RedactProxyURL(norm.ProxyURL)
	return protocol.NetworkAccelConfigView{
		Mode:                string(norm.Mode),
		ProxyURL:            maskedProxy,
		HasProxyCredentials: hasCreds,
		MirrorURL:           norm.MirrorURL,
		NoProxy:             norm.NoProxy,
		ApplyToRuntimes:     norm.ApplyToRuntimes,
		EffectiveSource:     source,
		UpdatedAt:           updatedAt,
	}
}

func redactSecretFromText(msg, rawProxy string) string {
	trimmed := strings.TrimSpace(rawProxy)
	if trimmed == "" || msg == "" {
		return msg
	}
	masked, hasCreds := updater.RedactProxyURL(trimmed)
	if !hasCreds {
		return msg
	}
	out := strings.ReplaceAll(msg, trimmed, masked)
	if u, err := url.Parse(trimmed); err == nil && u.User != nil {
		out = strings.ReplaceAll(out, u.String(), masked)
		if pass, ok := u.User.Password(); ok && pass != "" {
			out = strings.ReplaceAll(out, pass, "***")
		}
	}
	return out
}

func formatNetworkAuditDetail(mode, maskedProxy, mirrorURL string, applyToRuntimes bool, errMsg string) string {
	parts := []string{
		"mode=" + strings.TrimSpace(mode),
		fmt.Sprintf("apply_to_runtimes=%t", applyToRuntimes),
	}
	if p := strings.TrimSpace(maskedProxy); p != "" {
		parts = append(parts, "proxy="+p)
	}
	if m := strings.TrimSpace(mirrorURL); m != "" {
		parts = append(parts, "mirror="+m)
	}
	if e := strings.TrimSpace(errMsg); e != "" {
		parts = append(parts, "err="+e)
	}
	return strings.Join(parts, " ")
}
