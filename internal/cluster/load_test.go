package cluster

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
)

// fakeDRM is a drm folder with those cards, each its amdgpu files (name -> text) in its device folder, and the
// connectors the kernel lists beside them.
func fakeDRM(t *testing.T, cards map[string]map[string]string) string {
	t.Helper()
	drm := t.TempDir()
	for card, files := range cards {
		dev := filepath.Join(drm, card, "device")
		if err := os.MkdirAll(dev, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dev, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return drm
}

// amdgpu are an amdgpu card's files: its use in %, its video memory used and in total, in bytes.
func amdgpu(busy, used, total string) map[string]string {
	return map[string]string{"gpu_busy_percent": busy + "\n", "mem_info_vram_used": used + "\n", "mem_info_vram_total": total + "\n"}
}

// stubNvidiaSMI puts first on PATH an nvidia-smi that prints out and exits with code, and nothing else of the
// machine's: no nvidia-smi of its own.
func stubNvidiaSMI(t *testing.T, out string, code int) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$*\" = '--query-gpu=utilization.gpu,memory.used,memory.total --format=csv,noheader,nounits' ] || exit 9\nprintf '%s' '" + out + "'\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(filepath.Join(bin, "nvidia-smi"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

// noNvidiaSMI leaves no nvidia-smi on PATH.
func noNvidiaSMI(t *testing.T) { t.Setenv("PATH", t.TempDir()) }

// readGPU is what gpuIn reads under drm, as text: "GPU 41 · VRAM 12.5", "GPU 25" for a GPU without video memory of
// its own, "" for none.
func readGPU(drm string) string {
	return shown(gpuIn(drm))
}

// shown is GPU's or gpuIn's outcome as readGPU gives it; "VRAM without GPU" for video memory with no use.
func shown(gpuPct, vramPct *float64) string {
	switch {
	case gpuPct == nil && vramPct == nil:
		return ""
	case gpuPct == nil:
		return "VRAM without GPU"
	case vramPct == nil:
		return "GPU " + strconv.FormatFloat(*gpuPct, 'f', -1, 64)
	}
	return "GPU " + strconv.FormatFloat(*gpuPct, 'f', -1, 64) + " · VRAM " + strconv.FormatFloat(*vramPct, 'f', -1, 64)
}

// AMD GPUs: of two cards, the one with more video memory in total; a card without the amdgpu files (another
// driver's) and the connectors left out.
func TestAMDGPU(t *testing.T) {
	noNvidiaSMI(t)
	drm := fakeDRM(t, map[string]map[string]string{
		"card0":      amdgpu("3", "268435456", "536870912"),     // integrated: 512 MiB, half used
		"card1":      amdgpu("41", "2147483648", "17179869184"), // discrete: 16 GiB, 2 used
		"card2":      {"vendor": "0x8086\n"},                    // another driver's
		"card1-DP-1": amdgpu("99", "1", "99999999999999"),       // a connector, never a card
		"renderD128": amdgpu("99", "1", "99999999999999"),
	})
	if got, want := readGPU(drm), "GPU 41 · VRAM 12.5"; got != want {
		t.Fatalf("two cards: %q, want %q", got, want)
	}
	// GPU reads the folder TEAM_DRM names.
	t.Setenv("TEAM_DRM", drm)
	if got, want := shown(GPU()), "GPU 41 · VRAM 12.5"; got != want {
		t.Fatalf("TEAM_DRM: %q, want %q", got, want)
	}
	// Only the card without the files: no GPU.
	if got := readGPU(fakeDRM(t, map[string]map[string]string{"card0": {"vendor": "0x8086\n"}})); got != "" {
		t.Fatalf("a card without the amdgpu files: %q, want none", got)
	}
	// A card with a file unreadable, or no video memory at all: left out.
	drm = fakeDRM(t, map[string]map[string]string{
		"card0": amdgpu("n/a", "1", "2"),
		"card1": amdgpu("5", "0", "0"),
	})
	if got := readGPU(drm); got != "" {
		t.Fatalf("unreadable cards: %q, want none", got)
	}
	// No drm folder at all (macOS): no GPU.
	if got := readGPU(filepath.Join(t.TempDir(), "none")); got != "" {
		t.Fatalf("no drm folder: %q, want none", got)
	}
}

// NVIDIA GPUs, read with nvidia-smi: one, two (the one with more video memory in total), its output unreadable,
// nvidia-smi failing; and with an AMD card beside, the one with more video memory whichever its source.
func TestNvidiaGPU(t *testing.T) {
	empty := t.TempDir()
	cases := []struct {
		name string
		out  string
		code int
		want string
	}{
		{"one GPU", "37, 3072, 8192\n", 0, "GPU 37 · VRAM 37.5"},
		{"two GPUs", "5, 100, 4096\n88, 20480, 24576\n", 0, "GPU 88 · VRAM 83.3"},
		{"a line unreadable, the other read", "[N/A], [N/A], 4096\n12, 1024, 2048\n", 0, "GPU 12 · VRAM 50"},
		{"unreadable output", "No devices were found\n", 0, ""},
		{"nvidia-smi failing", "NVIDIA-SMI has failed because it couldn't communicate with the NVIDIA driver.\n", 9, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubNvidiaSMI(t, c.out, c.code)
			if got := readGPU(empty); got != c.want {
				t.Fatalf("%q, want %q", got, c.want)
			}
		})
	}
	// An AMD card of 16 GiB beside an NVIDIA one of 8: the AMD one; beside one of 24: the NVIDIA one.
	drm := fakeDRM(t, map[string]map[string]string{"card0": amdgpu("41", "2147483648", "17179869184")})
	stubNvidiaSMI(t, "37, 3072, 8192\n", 0)
	if got, want := readGPU(drm), "GPU 41 · VRAM 12.5"; got != want {
		t.Fatalf("AMD with more video memory: %q, want %q", got, want)
	}
	stubNvidiaSMI(t, "88, 20480, 24576\n", 0)
	if got, want := readGPU(drm), "GPU 88 · VRAM 83.3"; got != want {
		t.Fatalf("NVIDIA with more video memory: %q, want %q", got, want)
	}
}

// writeRC6 writes an i915 card's gt/gt0/rc6_residency_ms under drm: the milliseconds its first GT has spent in
// RC6, its idle state, since boot.
func writeRC6(t *testing.T, drm, card, ms string) {
	t.Helper()
	gt := filepath.Join(drm, card, "gt", "gt0")
	if err := os.MkdirAll(gt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gt, "rc6_residency_ms"), []byte(ms+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Intel GPUs, from the i915 driver's RC6 residency: nothing at the first reading; then the share of the time
// between two readings spent out of RC6, without video memory; a card without the file, or with a value
// unreadable, left out.
func TestIntelGPU(t *testing.T) {
	noNvidiaSMI(t)
	f := clock.NewFake(time.Unix(1_800_000_000, 0))
	t.Cleanup(clock.Use(f))
	drm := fakeDRM(t, map[string]map[string]string{"card1": {"vendor": "0x8086\n"}}) // no rc6_residency_ms: left out
	writeRC6(t, drm, "card0", "1000")
	writeRC6(t, drm, "card2", "n/a")
	read := func(advance time.Duration, idle string) string {
		f.Advance(advance)
		writeRC6(t, drm, "card0", idle)
		return readGPU(drm)
	}
	steps := []struct {
		name    string
		advance time.Duration
		idle    string
		want    string
	}{
		{"the first reading: nothing yet", 0, "1000", ""},
		{"10 s later, 7.5 of them in RC6", 10 * time.Second, "8500", "GPU 25"},
		{"10 s later, all of them in RC6: idle", 10 * time.Second, "18500", "GPU 0"},
		{"4 s later, none of them in RC6: busy", 4 * time.Second, "18500", "GPU 100"},
		{"more time in RC6 than went by (the counter started over higher): 0, not below", 10 * time.Second, "4294962296", "GPU 0"},
		{"10 s later, 7 of them in RC6, the driver's u32 wrapping past 0", 10 * time.Second, "2000", "GPU 30"},
	}
	for _, s := range steps {
		if got := read(s.advance, s.idle); got != s.want {
			t.Fatalf("%s: %q, want %q", s.name, got, s.want)
		}
	}
}

// An Intel GPU counts no video memory: an AMD card beside it is the machine's, whichever card comes first.
func TestIntelAndAMDGPU(t *testing.T) {
	noNvidiaSMI(t)
	f := clock.NewFake(time.Unix(1_800_000_000, 0))
	t.Cleanup(clock.Use(f))
	drm := fakeDRM(t, map[string]map[string]string{"card1": amdgpu("41", "2147483648", "17179869184")})
	writeRC6(t, drm, "card0", "1000")
	for range 2 {
		if got, want := readGPU(drm), "GPU 41 · VRAM 12.5"; got != want {
			t.Fatalf("%q, want %q", got, want)
		}
		f.Advance(10 * time.Second)
	}
	// With the card numbers the other way round.
	drm = fakeDRM(t, map[string]map[string]string{"card0": amdgpu("41", "2147483648", "17179869184")})
	writeRC6(t, drm, "card1", "1000")
	for range 2 {
		if got, want := readGPU(drm), "GPU 41 · VRAM 12.5"; got != want {
			t.Fatalf("the other way round: %q, want %q", got, want)
		}
		f.Advance(10 * time.Second)
	}
}
