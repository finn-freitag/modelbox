package node

import (
	"bufio"
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// HardwareProbe detects node hardware. Paths are overridable for tests.
type HardwareProbe struct {
	ProcMeminfo string // default /proc/meminfo
	SysDRM      string // default /sys/class/drm
	DiskPath    string // file system for disk free/total
	// NvidiaSMI is the nvidia-smi binary name or path ("" disables).
	NvidiaSMI string
}

// DefaultHardwareProbe returns a probe for the real system.
func DefaultHardwareProbe(diskPath string) *HardwareProbe {
	return &HardwareProbe{ProcMeminfo: "/proc/meminfo", SysDRM: "/sys/class/drm", DiskPath: diskPath, NvidiaSMI: "nvidia-smi"}
}

// Detect returns the hardware description sent in Hello. Every part is
// best-effort; undetectable values are 0.
func (p *HardwareProbe) Detect(ctx context.Context) *modelboxv1.Hardware {
	hw := &modelboxv1.Hardware{CpuCores: int32(runtime.NumCPU()), Os: runtime.GOOS, Arch: runtime.GOARCH}
	if mi, err := readMeminfo(p.ProcMeminfo); err == nil {
		hw.RamBytes = mi["MemTotal"]
	}
	hw.DiskFreeBytes, hw.DiskTotalBytes = diskUsage(p.DiskPath)
	hw.Gpus = p.GPUs(ctx)
	return hw
}

// RAMUsed returns MemTotal - MemAvailable of the host (0 if unknown).
func (p *HardwareProbe) RAMUsed() int64 {
	mi, err := readMeminfo(p.ProcMeminfo)
	if err != nil {
		return 0
	}
	if avail, ok := mi["MemAvailable"]; ok {
		return mi["MemTotal"] - avail
	}
	return mi["MemTotal"] - mi["MemFree"] - mi["Buffers"] - mi["Cached"]
}

// DiskFree returns free bytes of the disk path (0 if unknown).
func (p *HardwareProbe) DiskFree() int64 {
	free, _ := diskUsage(p.DiskPath)
	return free
}

// readMeminfo parses /proc/meminfo into bytes.
func readMeminfo(path string) (map[string]int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]int64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(v)
		if len(fields) == 0 {
			continue
		}
		n, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		if len(fields) > 1 && strings.EqualFold(fields[1], "kB") {
			n *= 1024
		}
		out[k] = n
	}
	if _, ok := out["MemTotal"]; !ok {
		return nil, fmt.Errorf("%s: no MemTotal", path)
	}
	return out, sc.Err()
}

var pciVendors = map[string]string{"0x10de": "nvidia", "0x1002": "amd", "0x8086": "intel"}

// GPUs detects GPUs via nvidia-smi (if installed) and /sys/class/drm.
// NVIDIA cards found by nvidia-smi replace their DRM entries.
func (p *HardwareProbe) GPUs(ctx context.Context) []*modelboxv1.GPU {
	var out []*modelboxv1.GPU
	nvidia := p.nvidiaSMI(ctx)
	out = append(out, nvidia...)
	cards, _ := filepath.Glob(filepath.Join(p.SysDRM, "card*"))
	for _, c := range cards {
		base := filepath.Base(c)
		if strings.Contains(base, "-") { // connectors like card0-HDMI-A-1
			continue
		}
		vendorID := readTrim(filepath.Join(c, "device", "vendor"))
		vendor, ok := pciVendors[vendorID]
		if !ok || (vendor == "nvidia" && len(nvidia) > 0) {
			continue
		}
		g := &modelboxv1.GPU{Vendor: vendor}
		dev := readTrim(filepath.Join(c, "device", "device"))
		g.Name = fmt.Sprintf("%s GPU %s", strings.ToUpper(vendor[:1])+vendor[1:], dev)
		if v, err := strconv.ParseInt(readTrim(filepath.Join(c, "device", "mem_info_vram_total")), 10, 64); err == nil {
			g.VramBytes = v // amdgpu
		}
		out = append(out, g)
	}
	return out
}

func (p *HardwareProbe) nvidiaSMI(ctx context.Context) []*modelboxv1.GPU {
	if p.NvidiaSMI == "" {
		return nil
	}
	bin, err := exec.LookPath(p.NvidiaSMI)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--query-gpu=name,memory.total", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil
	}
	recs, err := csv.NewReader(strings.NewReader(string(out))).ReadAll()
	if err != nil {
		return nil
	}
	var gpus []*modelboxv1.GPU
	for _, r := range recs {
		if len(r) < 2 {
			continue
		}
		g := &modelboxv1.GPU{Vendor: "nvidia", Name: strings.TrimSpace(r[0])}
		if mib, err := strconv.ParseInt(strings.TrimSpace(r[1]), 10, 64); err == nil {
			g.VramBytes = mib << 20
		}
		gpus = append(gpus, g)
	}
	return gpus
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
