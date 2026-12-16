package cluster

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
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

type gpuRead struct {
	gpu, vram float64
	ok        bool
}

func readGPU(drm string) gpuRead {
	g, v, ok := gpuIn(drm)
	return gpuRead{g, v, ok}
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
	if got, want := readGPU(drm), (gpuRead{41, 12.5, true}); got != want {
		t.Fatalf("two cards: %+v, want %+v", got, want)
	}
	// GPU reads the folder TEAM_DRM names.
	t.Setenv("TEAM_DRM", drm)
	if g, v, ok := GPU(); (gpuRead{g, v, ok}) != (gpuRead{41, 12.5, true}) {
		t.Fatalf("TEAM_DRM: %v %v %v", g, v, ok)
	}
	// Only the card without the files: no GPU.
	if got := readGPU(fakeDRM(t, map[string]map[string]string{"card0": {"vendor": "0x8086\n"}})); got.ok {
		t.Fatalf("a card without the amdgpu files: %+v, want none", got)
	}
	// A card with a file unreadable, or no video memory at all: left out.
	drm = fakeDRM(t, map[string]map[string]string{
		"card0": amdgpu("n/a", "1", "2"),
		"card1": amdgpu("5", "0", "0"),
	})
	if got := readGPU(drm); got.ok {
		t.Fatalf("unreadable cards: %+v, want none", got)
	}
	// No drm folder at all (macOS): no GPU.
	if got := readGPU(filepath.Join(t.TempDir(), "none")); got.ok {
		t.Fatalf("no drm folder: %+v, want none", got)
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
		want gpuRead
	}{
		{"one GPU", "37, 3072, 8192\n", 0, gpuRead{37, 37.5, true}},
		{"two GPUs", "5, 100, 4096\n88, 20480, 24576\n", 0, gpuRead{88, 83.3, true}},
		{"a line unreadable, the other read", "[N/A], [N/A], 4096\n12, 1024, 2048\n", 0, gpuRead{12, 50, true}},
		{"unreadable output", "No devices were found\n", 0, gpuRead{}},
		{"nvidia-smi failing", "NVIDIA-SMI has failed because it couldn't communicate with the NVIDIA driver.\n", 9, gpuRead{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubNvidiaSMI(t, c.out, c.code)
			if got := readGPU(empty); got != c.want {
				t.Fatalf("%+v, want %+v", got, c.want)
			}
		})
	}
	// An AMD card of 16 GiB beside an NVIDIA one of 8: the AMD one; beside one of 24: the NVIDIA one.
	drm := fakeDRM(t, map[string]map[string]string{"card0": amdgpu("41", "2147483648", "17179869184")})
	stubNvidiaSMI(t, "37, 3072, 8192\n", 0)
	if got, want := readGPU(drm), (gpuRead{41, 12.5, true}); got != want {
		t.Fatalf("AMD with more video memory: %+v, want %+v", got, want)
	}
	stubNvidiaSMI(t, "88, 20480, 24576\n", 0)
	if got, want := readGPU(drm), (gpuRead{88, 83.3, true}); got != want {
		t.Fatalf("NVIDIA with more video memory: %+v, want %+v", got, want)
	}
}
