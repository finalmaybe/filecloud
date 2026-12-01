package webconsole

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func readPhysicalMemory(ctx context.Context) capacityReading {
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return capacityReading{}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/vm_stat")
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	data, err := cmd.Output()
	if err != nil {
		return capacityReading{}
	}
	return parseVMStat(string(data), total)
}

func parseVMStat(data string, total uint64) capacityReading {
	header, stats, _ := strings.Cut(data, "\n")
	var pageSize uint64
	if _, err := fmt.Sscanf(header, "Mach Virtual Memory Statistics: (page size of %d bytes)", &pageSize); err != nil || pageSize == 0 || total == 0 {
		return capacityReading{}
	}
	pages := make(map[string]uint64, 4)
	for line := range strings.SplitSeq(stats, "\n") {
		key, value, _ := strings.Cut(line, ":")
		switch key {
		case "Anonymous pages", "Pages purgeable", "Pages wired down", "Pages occupied by compressor":
			n, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(value), "."), 10, 64)
			if _, duplicate := pages[key]; duplicate || err != nil {
				return capacityReading{}
			}
			pages[key] = n
		}
	}
	if len(pages) != 4 || pages["Pages purgeable"] > pages["Anonymous pages"] {
		return capacityReading{}
	}
	// Count non-purgeable anonymous pages, wired memory, and the compressor's physical footprint.
	// The uncompressed page count and swap counters do not represent resident RAM.
	var used uint64
	for _, n := range []uint64{pages["Anonymous pages"] - pages["Pages purgeable"], pages["Pages wired down"], pages["Pages occupied by compressor"]} {
		if n > (total-used)/pageSize {
			return capacityReading{}
		}
		used += n * pageSize
	}
	return capacityReading{Value: used, Total: total}
}
