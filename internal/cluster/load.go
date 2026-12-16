package cluster

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/proc"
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

// drmFolder is the kernel's folder of the GPUs (Linux).
const drmFolder = "/sys/class/drm"

// GPU is the machine's GPU use and its video memory in use, in %, rounded to one decimal: of its AMD GPUs
// (amdGPUs, under TEAM_DRM, for the tests: several daemons on one host, each with a folder of its own; else
// drmFolder) and its NVIDIA ones (nvidiaGPUs), the one with the most video memory in total. ok is false when the
// machine has no GPU that can be read.
func GPU() (gpuPct, vramPct float64, ok bool) {
	drm := os.Getenv("TEAM_DRM")
	if drm == "" {
		drm = drmFolder
	}
	return gpuIn(drm)
}

// gpuIn is GPU with the AMD GPUs read under that drm folder.
func gpuIn(drm string) (gpuPct, vramPct float64, ok bool) {
	var g gpu
	for _, c := range append(amdGPUs(drm), nvidiaGPUs()...) {
		if !ok || c.total > g.total {
			g, ok = c, true
		}
	}
	if !ok {
		return 0, 0, false
	}
	return round1(g.busy), round1(g.used / g.total * 100), true
}

// gpu is one GPU as read: its use in %, and its video memory in use and in total, in bytes.
type gpu struct {
	busy, used, total float64
}

// amdGPUs are the GPUs the kernel's amdgpu driver tells of under drm: each card<N> whose device folder holds
// gpu_busy_percent, mem_info_vram_used and mem_info_vram_total (in bytes), read as they are, no tool and no root
// needed. A card without them (another driver's) is left out, as are the card's connectors (card<N>-DP-1).
func amdGPUs(drm string) []gpu {
	var out []gpu
	for _, card := range fsx.Glob(filepath.Join(drm, "card*")) {
		if _, ok := fsx.Digits(strings.TrimPrefix(filepath.Base(card), "card")); !ok {
			continue
		}
		dev := filepath.Join(card, "device")
		busy, ok1 := fsx.Number(filepath.Join(dev, "gpu_busy_percent"))
		used, ok2 := fsx.Number(filepath.Join(dev, "mem_info_vram_used"))
		total, ok3 := fsx.Number(filepath.Join(dev, "mem_info_vram_total"))
		if ok1 && ok2 && ok3 && total > 0 {
			out = append(out, gpu{busy: float64(busy), used: float64(used), total: float64(total)})
		}
	}
	return out
}

// mib is a mebibyte, in bytes: the unit nvidia-smi gives the video memory in.
const mib = 1 << 20

// nvidiaGPUs are the GPUs nvidia-smi tells of, one line each (its use in %, its video memory used and in total
// in MiB); none when nvidia-smi is not on PATH or fails. A line it cannot read (a value [N/A]) is left out.
func nvidiaGPUs() []gpu {
	res := proc.Run("", "nvidia-smi", "--query-gpu=utilization.gpu,memory.used,memory.total", "--format=csv,noheader,nounits")
	if !res.OK() {
		return nil
	}
	var out []gpu
	for line := range strings.Lines(res.Stdout) {
		fields := strings.Split(line, ",")
		if len(fields) != 3 {
			continue
		}
		var v [3]float64
		read := true
		for i, f := range fields {
			n, err := strconv.ParseFloat(strings.TrimSpace(f), 64)
			if err != nil {
				read = false
				break
			}
			v[i] = n
		}
		if read && v[2] > 0 {
			out = append(out, gpu{busy: v[0], used: v[1] * mib, total: v[2] * mib})
		}
	}
	return out
}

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
