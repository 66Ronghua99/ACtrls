package protocol

type BundledSkillStatus struct {
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	SHA256        string `json:"sha256"`
	ManagedStatus string `json:"managed_status"` // installed | outdated | missing
}

type AgentSkillLinkStatus struct {
	Skill          string `json:"skill"`
	Status         string `json:"status"` // installed | outdated | missing | conflict
	LinkPath       string `json:"link_path"`
	ExistingTarget string `json:"existing_target,omitempty"`
}

type AgentSkillsTargetStatus struct {
	Agent        string                 `json:"agent"` // agy | codex | omp | kimi-code
	Label        string                 `json:"label"`
	Enabled      bool                   `json:"enabled"`
	SkillsDir    string                 `json:"skills_dir"`
	DirExists    bool                   `json:"dir_exists"`
	IsSymlinkDir bool                   `json:"is_symlink_dir"`
	ResolvedDir  string                 `json:"resolved_dir"`
	SharedWith   []string               `json:"shared_with,omitempty"`
	Status       string                 `json:"status"` // installed | partial | outdated | conflict | not_installed
	Skills       []AgentSkillLinkStatus `json:"skills"`
}

type MachineSkillsStatusResponse struct {
	ManagedDir        string                    `json:"managed_dir"`
	BundleHash        string                    `json:"bundle_hash"`
	ManifestUpdatedAt int64                     `json:"manifest_updated_at,omitempty"`
	ActrlCLIPath      string                    `json:"actrl_cli_path,omitempty"`
	ActrlCLIAvailable bool                      `json:"actrl_cli_available"`
	EnabledCLIs       []string                  `json:"enabled_clis,omitempty"`
	Skills            []BundledSkillStatus      `json:"skills"`
	Targets           []AgentSkillsTargetStatus `json:"targets"`
	NeedsUpdate       bool                      `json:"needs_update"`
	Conflicts         []string                  `json:"conflicts,omitempty"`
}

type SyncMachineSkillsRequest struct {
	Agents []string `json:"agents,omitempty"`
}

type UninstallMachineSkillsRequest struct {
	Agents []string `json:"agents,omitempty"`
}
