package cluster

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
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
// (amdGPUs), its NVIDIA ones (nvidiaGPUs) and its Intel ones (intelGPUs), the one with the most video memory in
// total, an Intel GPU counting none: a discrete card wins, an Intel GPU alone is the machine's. The drm folder read
// is TEAM_DRM's, for the tests (several daemons on one host, each with a folder of its own), else drmFolder. gpuPct
// is nil when the machine has no GPU that can be read; vramPct is nil as gpuPct is, and for a GPU without video
// memory of its own (an Intel one).
func GPU() (gpuPct, vramPct *float64) {
	drm := os.Getenv("TEAM_DRM")
	if drm == "" {
		drm = drmFolder
	}
	return gpuIn(drm)
}

// gpuIn is GPU with the AMD and Intel GPUs read under that drm folder.
func gpuIn(drm string) (gpuPct, vramPct *float64) {
	var g gpu
	ok := false
	for _, c := range slices.Concat(amdGPUs(drm), nvidiaGPUs(), intelGPUs(drm)) {
		if !ok || c.total > g.total {
			g, ok = c, true
		}
	}
	if !ok {
		return nil, nil
	}
	busy := round1(g.busy)
	if g.total == 0 {
		return &busy, nil
	}
	used := round1(g.used / g.total * 100)
	return &busy, &used
}

// gpu is one GPU as read: its use in %, and its video memory in use and in total, in bytes; total is 0 for a
// GPU without video memory of its own (an Intel one).
type gpu struct {
	busy, used, total float64
}

// cards are the GPUs' folders under drm, card<N>, without the cards' connectors (card<N>-DP-1).
func cards(drm string) []string {
	var out []string
	for _, card := range fsx.Glob(filepath.Join(drm, "card*")) {
		if _, ok := fsx.Digits(strings.TrimPrefix(filepath.Base(card), "card")); ok {
			out = append(out, card)
		}
	}
	return out
}

// amdGPUs are the GPUs the kernel's amdgpu driver tells of under drm: each card whose device folder holds
// gpu_busy_percent, mem_info_vram_used and mem_info_vram_total (in bytes), read as they are, no tool and no root
// needed. A card without them (another driver's) is left out.
func amdGPUs(drm string) []gpu {
	var out []gpu
	for _, card := range cards(drm) {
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

// rc6 is the previous reading of each Intel GPU, by its card's folder, kept from one call of intelGPUs to the next
// as gopsutil keeps the CPU's from one call of Load to the next.
var rc6 = struct {
	sync.Mutex
	prev map[string]rc6Reading
}{prev: map[string]rc6Reading{}}

// rc6Reading is one reading of an Intel GPU: the time its first GT has spent in RC6, its idle state, since boot, in
// milliseconds, a u32 as the i915 driver gives it, and when it was read.
type rc6Reading struct {
	idle uint32
	at   time.Time
}

// intelGPUs are the GPUs the kernel's i915 driver tells of under drm: each card whose gt/gt0/rc6_residency_ms can be
// read, no tool and no root needed. Its use is the share of the time since the previous call that it spent out of
// RC6, 100 × (1 − Δidle / Δtime), kept between 0 and 100, Δidle taken as the driver's u32 counts it, across its
// wrap; a card read for the first time is left out, as one without the file (another driver's). It has no video
// memory of its own.
func intelGPUs(drm string) []gpu {
	rc6.Lock()
	defer rc6.Unlock()
	now := clock.Now()
	var out []gpu
	for _, card := range cards(drm) {
		idle, err := strconv.ParseUint(fsx.Read(filepath.Join(card, "gt", "gt0", "rc6_residency_ms")), 10, 32)
		if err != nil {
			continue
		}
		prev, seen := rc6.prev[card]
		rc6.prev[card] = rc6Reading{idle: uint32(idle), at: now}
		elapsed := float64(now.Sub(prev.at)) / float64(time.Millisecond)
		if !seen || elapsed <= 0 {
			continue
		}
		share := float64(uint32(idle)-prev.idle) / elapsed
		out = append(out, gpu{busy: 100 * (1 - min(share, 1))})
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
