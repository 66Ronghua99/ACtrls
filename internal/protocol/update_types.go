package protocol

// ReleaseArtifact describes a downloadable release tarball and its integrity metadata.
type ReleaseArtifact struct {
	Filename string `json:"filename"`
	URL      string `json:"url"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
}

// ReleaseCommit describes a single commit entry included in an UpdateManifest.
type ReleaseCommit struct {
	SHA     string `json:"sha"`
	Type    string `json:"type"`
	Subject string `json:"subject"`
	Date    string `json:"date"`
}

// UpdateManifest is the standardized manifest.json schema published by both
// formal GitHub Releases (release channel) and rolling dev-latest pre-releases (dev channel).
type UpdateManifest struct {
	SchemaVersion int                        `json:"schema_version"`
	Channel       string                     `json:"channel"`
	Version       string                     `json:"version"`
	Tag           string                     `json:"tag"`
	Commit        string                     `json:"commit"`
	ShortCommit   string                     `json:"short_commit,omitempty"`
	BuiltAt       string                     `json:"built_at"`
	ReleaseURL    string                     `json:"release_url,omitempty"`
	BaseTag       string                     `json:"base_tag,omitempty"`
	Notes         string                     `json:"notes,omitempty"`
	Commits       []ReleaseCommit            `json:"commits,omitempty"`
	Artifacts     map[string]ReleaseArtifact `json:"artifacts"`
}

// SelfUpdateRequest is the signed write payload for agent self_update and Hub hub_self_update commands.
type SelfUpdateRequest struct {
	Channel  string `json:"channel"`
	Version  string `json:"version"`
	Commit   string `json:"commit,omitempty"`
	AssetURL string `json:"asset_url"`
	SHA256   string `json:"sha256"`
}

// SelfUpdateResponse is returned by a node once the update binary is verified,
// swapped atomically, and scheduled for detached OS-service restart.
type SelfUpdateResponse struct {
	Status          string `json:"status"`
	PreviousVersion string `json:"previous_version"`
	TargetVersion   string `json:"target_version"`
	Message         string `json:"message,omitempty"`
}

// SystemVersionResponse is returned by Hub GET /api/system/version.
type SystemVersionResponse struct {
	Version          string `json:"version"`
	Channel          string `json:"channel"`
	Commit           string `json:"commit,omitempty"`
	ShortCommit      string `json:"short_commit,omitempty"`
	BuildTime        string `json:"build_time,omitempty"`
	OS               string `json:"os"`
	Arch             string `json:"arch"`
	Eligible         bool   `json:"eligible"`
	IneligibleReason string `json:"ineligible_reason,omitempty"`
}

// UpdateNodeStatus describes the current version and update eligibility of Hub or an agent node.
type UpdateNodeStatus struct {
	Role             string           `json:"role"`
	MachineID        string           `json:"machine_id,omitempty"`
	Name             string           `json:"name"`
	Online           bool             `json:"online"`
	Mode             string           `json:"mode,omitempty"`
	Version          string           `json:"version,omitempty"`
	Channel          string           `json:"channel,omitempty"`
	Commit           string           `json:"commit,omitempty"`
	OS               string           `json:"os,omitempty"`
	Arch             string           `json:"arch,omitempty"`
	UpdateAvailable  bool             `json:"update_available"`
	Eligible         bool             `json:"eligible"`
	IneligibleReason string           `json:"ineligible_reason,omitempty"`
	Artifact         *ReleaseArtifact `json:"artifact,omitempty"`
}

// SystemUpdatesResponse is returned by Hub GET /api/system/updates.
type SystemUpdatesResponse struct {
	Channel             string               `json:"channel"`
	Available           bool                 `json:"available"`
	CheckedAt           int64                `json:"checked_at"`
	Manifest            *UpdateManifest      `json:"manifest,omitempty"`
	CommitsSinceCurrent []ReleaseCommit      `json:"commits_since_current,omitempty"`
	Hub                 UpdateNodeStatus     `json:"hub"`
	Machines            []UpdateNodeStatus   `json:"machines"`
	ActiveRollout       *FleetUpdateSnapshot `json:"active_rollout,omitempty"`
}

// FleetMachineCommand pairs a target machine ID with its pre-signed self_update write envelope.
type FleetMachineCommand struct {
	MachineID string              `json:"machine_id"`
	Command   SignedWriteEnvelope `json:"command"`
}

// FleetUpdateRequest is submitted to Hub POST /api/system/fleet-update.
type FleetUpdateRequest struct {
	Channel              string                `json:"channel"`
	Version              string                `json:"version"`
	Commit               string                `json:"commit,omitempty"`
	ContinueOnAgentError bool                  `json:"continue_on_agent_error"`
	HubCommand           *SignedWriteEnvelope  `json:"hub_command,omitempty"`
	MachineCommands      []FleetMachineCommand `json:"machine_commands,omitempty"`
}

// FleetNodeProgress tracks live per-node progress during an in-memory fleet rollout.
type FleetNodeProgress struct {
	Role            string `json:"role"`
	MachineID       string `json:"machine_id,omitempty"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	PreviousVersion string `json:"previous_version,omitempty"`
	TargetVersion   string `json:"target_version,omitempty"`
	Error           string `json:"error,omitempty"`
	UpdatedAt       int64  `json:"updated_at"`
}

// FleetUpdateSnapshot represents the Hub in-memory state of an active or most recent fleet rollout.
type FleetUpdateSnapshot struct {
	RolloutID            string              `json:"rollout_id"`
	Channel              string              `json:"channel"`
	Version              string              `json:"version"`
	Commit               string              `json:"commit,omitempty"`
	Status               string              `json:"status"`
	ContinueOnAgentError bool                `json:"continue_on_agent_error"`
	StartedAt            int64               `json:"started_at"`
	UpdatedAt            int64               `json:"updated_at"`
	Hub                  *FleetNodeProgress  `json:"hub,omitempty"`
	Machines             []FleetNodeProgress `json:"machines"`
}

// NetworkAccelConfigView is the redacted, safe-to-display network acceleration
// configuration returned by both Hub (GET/PUT /api/system/network-config) and
// agent-server (get_machine_network_config / set_machine_network_config).
// Stored proxy credentials are never returned in plaintext.
type NetworkAccelConfigView struct {
	Mode                string `json:"mode"` // "direct" | "proxy" | "mirror"
	ProxyURL            string `json:"proxy_url,omitempty"`
	HasProxyCredentials bool   `json:"has_proxy_credentials,omitempty"`
	MirrorURL           string `json:"mirror_url,omitempty"`
	NoProxy             string `json:"no_proxy,omitempty"`
	ApplyToRuntimes     bool   `json:"apply_to_runtimes,omitempty"`
	EffectiveSource     string `json:"effective_source,omitempty"` // "config" | "store" | "flag" | "env" | "default"
	UpdatedAt           int64  `json:"updated_at,omitempty"`
}

// SetMachineNetworkConfigPayload is the Ed25519-signed write payload for ActionSetMachineNetworkConfig.
type SetMachineNetworkConfigPayload struct {
	Mode                     string `json:"mode"`
	ProxyURL                 string `json:"proxy_url,omitempty"`
	PreserveProxyCredentials bool   `json:"preserve_proxy_credentials,omitempty"`
	MirrorURL                string `json:"mirror_url,omitempty"`
	NoProxy                  string `json:"no_proxy,omitempty"`
	ApplyToRuntimes          bool   `json:"apply_to_runtimes"`
}

// SetHubNetworkConfigPayload is the Ed25519-signed write payload for ActionSetHubNetworkConfig
// (signed with machine_id="hub" and action="set_hub_network_config").
type SetHubNetworkConfigPayload struct {
	Mode                     string `json:"mode"`
	ProxyURL                 string `json:"proxy_url,omitempty"`
	PreserveProxyCredentials bool   `json:"preserve_proxy_credentials,omitempty"`
	MirrorURL                string `json:"mirror_url,omitempty"`
}
