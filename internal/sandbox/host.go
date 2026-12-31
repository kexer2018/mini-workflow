package sandbox

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// ProbeHost reports actual host CPU, memory and workspace-filesystem usage.
func ProbeHost(workspaceRoot string) (Stats, error) {
	st := Stats{CPUCores: runtime.NumCPU(), MemGB: 8}
	if memGB, err := detectMemGB(); err == nil && memGB > 0 {
		st.MemGB = memGB
	}
	if workspaceRoot == "" {
		workspaceRoot = "."
	}
	if abs, err := filepath.Abs(workspaceRoot); err == nil {
		workspaceRoot = abs
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(workspaceRoot, &fs); err == nil {
		blockSize := float64(fs.Bsize)
		total := float64(fs.Blocks) * blockSize
		used := float64(fs.Blocks-fs.Bfree) * blockSize
		st.DiskTotalGB = round2(total / (1 << 30))
		st.DiskUsedGB = round2(used / (1 << 30))
	} else {
		return st, errors.New("statfs workspace failed: " + err.Error())
	}
	return st, nil
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}

func detectMemGB() (float64, error) {
	if f, err := os.Open("/proc/meminfo"); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "MemTotal:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					kb, err := strconv.ParseFloat(fields[1], 64)
					if err == nil && kb > 0 {
						return kb / (1024 * 1024), nil
					}
				}
			}
		}
	}
	// macOS/BSD fallback.
	out, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
	if err != nil {
		return 0, err
	}
	bytes, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || bytes <= 0 {
		return 0, errors.New("parse hw.memsize failed")
	}
	return bytes / (1024 * 1024 * 1024), nil
}
