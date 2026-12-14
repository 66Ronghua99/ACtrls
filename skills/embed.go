package bundledskills

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

//go:embed */SKILL.md
var embeddedFS embed.FS

// BundledSkill describes a single platform skill embedded in the agent-server binary.
type BundledSkill struct {
	Name        string
	Description string
	Content     []byte
	SHA256      string
}

// List returns all bundled ACtrls platform skills in deterministic alphabetical order
// along with an overall bundle SHA-256 hash.
func List() ([]BundledSkill, string, error) {
	entries, err := fs.ReadDir(embeddedFS, ".")
	if err != nil {
		return nil, "", fmt.Errorf("read embedded skills: %w", err)
	}
	var skills []BundledSkill
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		raw, err := fs.ReadFile(embeddedFS, path.Join(name, "SKILL.md"))
		if err != nil {
			continue
		}
		sum := sha256.Sum256(raw)
		skills = append(skills, BundledSkill{
			Name:        name,
			Description: parseFrontmatterDescription(string(raw)),
			Content:     raw,
			SHA256:      hex.EncodeToString(sum[:]),
		})
	}
	sort.Slice(skills, func(i, j int) bool {
		return skills[i].Name < skills[j].Name
	})

	h := sha256.New()
	for _, s := range skills {
		h.Write([]byte(s.Name))
		h.Write([]byte{0})
		h.Write([]byte(s.SHA256))
		h.Write([]byte{'\n'})
	}
	return skills, hex.EncodeToString(h.Sum(nil)), nil
}

func parseFrontmatterDescription(md string) string {
	lines := strings.Split(md, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "---" {
			break
		}
		if strings.HasPrefix(line, "description:") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "description:"))
			val = strings.Trim(val, `"'`)
			return val
		}
	}
	return ""
}
