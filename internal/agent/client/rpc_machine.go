package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/66Ronghua99/Hydra/internal/updater"
)

func (tc *TunnelClient) dispatchMachineRead(action string) (any, *protocol.RPCError, bool) {
	switch action {
	case protocol.ActionGetMachineSkillsStatus:
		sm := tc.skillsManager()
		if sm == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "skills manager not configured"}, true
		}
		resp, err := sm.Status()
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionGetMachineNetworkConfig:
		get := tc.networkConfigGetter()
		if get == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "network config not configured"}, true
		}
		return get(), nil, true

	default:
		return nil, nil, false
	}
}

func (tc *TunnelClient) dispatchMachineWrite(ctx context.Context, env protocol.SignedWriteEnvelope) (any, *protocol.RPCError, bool) {
	switch env.Action {
	case protocol.ActionSetMachineMode:
		var p struct {
			Mode string `json:"mode"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid mode payload"}, true
		}
		p.Mode = strings.TrimSpace(p.Mode)
		if p.Mode == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "mode is required"}, true
		}
		if err := tc.guard.SetMode(p.Mode); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}, true
		}
		mode := tc.guard.Mode()
		if mode == config.ModeReadOnly {
			if th := tc.taskHub(); th != nil {
				th.AbortAllActiveRuns(ctx, "machine switched to read-only kill-switch mode")
			}
			if sp := tc.sessionProvider(); sp != nil {
				sp.PauseAllPromptQueues(ctx, "Machine switched to read-only mode")
			}
		}
		_ = tc.EmitEvent(ctx, "machine.status", map[string]any{
			"machine_id": tc.cfg.MachineID,
			"online":     true,
			"mode":       mode,
		})
		return map[string]any{"mode": mode}, nil, true

	case protocol.ActionSyncMachineSkills:
		sm := tc.skillsManager()
		if sm == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "skills manager not configured"}, true
		}
		var req protocol.SyncMachineSkillsRequest
		if len(env.Payload) > 0 && string(bytes.TrimSpace(env.Payload)) != "null" {
			if err := json.Unmarshal(env.Payload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid sync_machine_skills payload"}, true
			}
		}
		resp, err := sm.Sync(req.Agents)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionUninstallMachineSkills:
		sm := tc.skillsManager()
		if sm == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "skills manager not configured"}, true
		}
		var req protocol.UninstallMachineSkillsRequest
		if len(env.Payload) > 0 && string(bytes.TrimSpace(env.Payload)) != "null" {
			if err := json.Unmarshal(env.Payload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid uninstall_machine_skills payload"}, true
			}
		}
		resp, err := sm.Uninstall(req.Agents)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionSelfUpdate:
		upd := tc.selfUpdater()
		if upd == nil {
			tc.guard.RecordAudit(protocol.ActionSelfUpdate, "rejected", "updater_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrUpdateNotSupported, Message: "self-updater not configured"}, true
		}
		var req protocol.SelfUpdateRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(protocol.ActionSelfUpdate, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid self_update payload"}, true
		}
		req.Channel = strings.TrimSpace(req.Channel)
		req.Version = strings.TrimSpace(req.Version)
		req.Commit = strings.TrimSpace(req.Commit)
		req.AssetURL = strings.TrimSpace(req.AssetURL)
		req.SHA256 = strings.TrimSpace(req.SHA256)
		if req.Channel == "" || req.Version == "" || req.AssetURL == "" || req.SHA256 == "" {
			tc.guard.RecordAudit(protocol.ActionSelfUpdate, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "channel, version, asset_url, and sha256 are required"}, true
		}
		if req.Channel != "release" && req.Channel != "dev" {
			tc.guard.RecordAudit(protocol.ActionSelfUpdate, "failed", "invalid_channel="+req.Channel)
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "channel must be release or dev"}, true
		}
		res, err := upd.Apply(ctx, updater.ApplyParams{
			Channel:  req.Channel,
			Version:  req.Version,
			Commit:   req.Commit,
			AssetURL: req.AssetURL,
			SHA256:   req.SHA256,
		})
		if err != nil {
			switch {
			case errors.Is(err, updater.ErrInProgress):
				tc.guard.RecordAudit(protocol.ActionSelfUpdate, "rejected", fmt.Sprintf("in_progress version=%s", req.Version))
				return nil, &protocol.RPCError{Code: protocol.ErrUpdateInProgress, Message: err.Error()}, true
			case errors.Is(err, updater.ErrNotSupported):
				tc.guard.RecordAudit(protocol.ActionSelfUpdate, "rejected", fmt.Sprintf("not_supported version=%s", req.Version))
				return nil, &protocol.RPCError{Code: protocol.ErrUpdateNotSupported, Message: err.Error()}, true
			default:
				tc.guard.RecordAudit(protocol.ActionSelfUpdate, "failed", fmt.Sprintf("version=%s err=%s", req.Version, err.Error()))
				return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}, true
			}
		}
		tc.guard.RecordAudit(protocol.ActionSelfUpdate, "ok", fmt.Sprintf("previous=%s target=%s commit=%s sha256=%s", res.PreviousVersion, res.TargetVersion, req.Commit, req.SHA256))
		return &protocol.SelfUpdateResponse{
			Status:          res.Status,
			PreviousVersion: res.PreviousVersion,
			TargetVersion:   res.TargetVersion,
		}, nil, true

	case protocol.ActionSetMachineNetworkConfig:
		set := tc.networkConfigSetter()
		if set == nil {
			tc.guard.RecordAudit(protocol.ActionSetMachineNetworkConfig, "rejected", "network_config_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "network config not configured"}, true
		}
		var req protocol.SetMachineNetworkConfigPayload
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(protocol.ActionSetMachineNetworkConfig, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid set_machine_network_config payload"}, true
		}
		view, rpcErr := set(req)
		if rpcErr != nil {
			maskedProxy, _ := updater.RedactProxyURL(req.ProxyURL)
			safeErr := redactSecretFromText(rpcErr.Message, req.ProxyURL)
			safeRPCErr := &protocol.RPCError{Code: rpcErr.Code, Message: safeErr}
			tc.guard.RecordAudit(
				protocol.ActionSetMachineNetworkConfig,
				"failed",
				formatNetworkAuditDetail(req.Mode, maskedProxy, req.MirrorURL, req.ApplyToRuntimes, safeErr),
			)
			return nil, safeRPCErr, true
		}
		maskedProxy, _ := updater.RedactProxyURL(view.ProxyURL)
		tc.guard.RecordAudit(
			protocol.ActionSetMachineNetworkConfig,
			"ok",
			formatNetworkAuditDetail(view.Mode, maskedProxy, view.MirrorURL, view.ApplyToRuntimes, ""),
		)
		return view, nil, true

	default:
		return nil, nil, false
	}
}
