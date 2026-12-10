package cluster

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

// Load is the machine's CPU use since the last call (the first one: since it started) and its RAM in use, in %,
// rounded to one decimal; 0 for one that cannot be read.
func Load() (cpuPct, ramPct float64) {
	if p, err := cpu.Percent(0, false); err == nil && len(p) > 0 {
		cpuPct = round1(p[0])
	}
	if v, err := mem.VirtualMemory(); err == nil {
		ramPct = round1(v.UsedPercent)
	}
	return cpuPct, ramPct
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

// AccountHash is the sha256 of the Claude account id of that Claude Code account folder ("" for the default
// one, ~/.claude): its oauthAccount.accountUuid in .claude.json, which sits in the folder itself when one is
// named (CLAUDE_CONFIG_DIR) and in the home folder otherwise. Never the email. "" when it cannot be read.
func AccountHash(configDir string) string {
	file := filepath.Join(os.Getenv("HOME"), ".claude.json")
	if configDir != "" {
		file = filepath.Join(configDir, ".claude.json")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	var c struct {
		OAuthAccount struct {
			AccountUUID string `json:"accountUuid"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal(b, &c) != nil || c.OAuthAccount.AccountUUID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(c.OAuthAccount.AccountUUID))
	return hex.EncodeToString(sum[:])
}
