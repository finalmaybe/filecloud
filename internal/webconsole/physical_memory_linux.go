package webconsole

import (
	"context"
	"math"
	"os"
	"strconv"
	"strings"
)

func readPhysicalMemory(_ context.Context) capacityReading {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return capacityReading{}
	}
	return parseMeminfo(string(data))
}

func parseMeminfo(data string) capacityReading {
	const kib = 1024
	values := make(map[string]uint64, 2)
	for line := range strings.SplitSeq(data, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || (key != "MemTotal" && key != "MemAvailable") {
			continue
		}
		fields := strings.Fields(value)
		if _, duplicate := values[key]; duplicate || len(fields) != 2 || fields[1] != "kB" {
			return capacityReading{}
		}
		n, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || n > math.MaxUint64/kib {
			return capacityReading{}
		}
		values[key] = n * kib
	}
	if len(values) != 2 {
		return capacityReading{}
	}
	return physicalMemoryFromAvailable(values["MemTotal"], values["MemAvailable"])
}
