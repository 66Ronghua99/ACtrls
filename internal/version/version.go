package version

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
)

// Build metadata variables overridden via Go -ldflags -X.
var (
	Version   = "dev-local"
	Channel   = "local"
	Commit    = ""
	BuildTime = ""
)

// Info describes the running binary's version and target platform metadata.
type Info struct {
	Version     string `json:"version"`
	Channel     string `json:"channel"`
	Commit      string `json:"commit,omitempty"`
	ShortCommit string `json:"short_commit,omitempty"`
	BuildTime   string `json:"build_time,omitempty"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
}

// Current returns the build metadata for the current binary.
func Current() Info {
	commit := strings.TrimSpace(Commit)
	short := commit
	if len(short) > 7 {
		short = short[:7]
	}
	return Info{
		Version:     strings.TrimSpace(Version),
		Channel:     strings.TrimSpace(Channel),
		Commit:      commit,
		ShortCommit: short,
		BuildTime:   strings.TrimSpace(BuildTime),
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
	}
}

// String formats version metadata for human-readable CLI output.
func (i Info) String() string {
	ver := strings.TrimSpace(i.Version)
	if ver == "" {
		ver = "unknown"
	}
	parts := []string{ver}
	if ch := strings.TrimSpace(i.Channel); ch != "" {
		parts = append(parts, fmt.Sprintf("channel=%s", ch))
	}
	commit := strings.TrimSpace(i.ShortCommit)
	if commit == "" {
		commit = strings.TrimSpace(i.Commit)
		if len(commit) > 7 {
			commit = commit[:7]
		}
	}
	if commit != "" {
		parts = append(parts, fmt.Sprintf("commit=%s", commit))
	}
	if bt := strings.TrimSpace(i.BuildTime); bt != "" {
		parts = append(parts, fmt.Sprintf("built=%s", bt))
	}
	if i.OS != "" || i.Arch != "" {
		parts = append(parts, fmt.Sprintf("%s/%s", i.OS, i.Arch))
	}
	return strings.Join(parts, " ")
}

func parseSemVer(raw string) ([3]int, bool) {
	var out [3]int
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return out, false
	}
	for idx, p := range parts {
		if p == "" {
			return out, false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return out, false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[idx] = n
	}
	return out, true
}

// CompareSemVer parses and compares two MAJOR.MINOR.PATCH versions (with optional leading "v").
// It returns (-1, true) if a < b, (0, true) if a == b, (1, true) if a > b, or (0, false) if either is invalid.
func CompareSemVer(a, b string) (int, bool) {
	va, okA := parseSemVer(a)
	vb, okB := parseSemVer(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if va[i] < vb[i] {
			return -1, true
		}
		if va[i] > vb[i] {
			return 1, true
		}
	}
	return 0, true
}

// IsNewerRelease returns true when both current and candidate are valid SemVer
// versions and candidate is strictly newer than current.
func IsNewerRelease(current, candidate string) bool {
	cmp, ok := CompareSemVer(current, candidate)
	return ok && cmp < 0
}

// NeedsUpdate reports whether a node running current should update to the target release/dev build.
func NeedsUpdate(current Info, targetChannel, targetVersion, targetCommit string) bool {
	curChan := strings.TrimSpace(current.Channel)
	tgtChan := strings.TrimSpace(targetChannel)
	curVer := strings.TrimSpace(current.Version)
	tgtVer := strings.TrimSpace(targetVersion)
	curCommit := strings.TrimSpace(current.Commit)
	tgtCommit := strings.TrimSpace(targetCommit)

	if tgtVer == "" && tgtCommit == "" {
		return false
	}

	if curChan == tgtChan {
		switch curChan {
		case "release":
			if cmp, ok := CompareSemVer(curVer, tgtVer); ok {
				return cmp < 0
			}
			if _, curOK := parseSemVer(curVer); !curOK {
				return curVer != tgtVer
			}
			return false
		case "dev":
			if tgtCommit != "" {
				return curCommit != tgtCommit
			}
			return curVer != tgtVer
		default:
			if tgtCommit != "" && curCommit != "" {
				return curCommit != tgtCommit
			}
			return curVer != tgtVer
		}
	}

	// Cross-channel switch (e.g., release <-> dev or local -> release/dev).
	return true
}
