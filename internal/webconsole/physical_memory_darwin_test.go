package webconsole

import (
	"strings"
	"testing"
)

func TestParseVMStat(t *testing.T) {
	const stats = `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                               100.
Pages inactive:                           150.
Pages purgeable:                           20.
Pages wired down:                         100.
File-backed pages:                        300.
Anonymous pages:                          200.
Pages stored in compressor:              900.
Pages occupied by compressor:              40.
Swapins:                               100000.
Swapouts:                              123456.
`
	for _, tc := range []struct {
		name, input string
		want        capacityReading
	}{
		{"counts actual compressor footprint not swap", stats, capacityReading{Value: 320 * 16384, Total: 1024 * 16384}},
		{"missing wired pages", strings.ReplaceAll(stats, "Pages wired down:", "Other pages:"), capacityReading{}},
		{"invalid page size", strings.ReplaceAll(stats, "16384 bytes", "0 bytes"), capacityReading{}},
		{"purgeable exceeds anonymous", strings.ReplaceAll(stats, "20.", "201."), capacityReading{}},
		{"used exceeds total", strings.ReplaceAll(stats, "40.", "1025."), capacityReading{}},
		{"overflow", strings.ReplaceAll(stats, "40.", "18446744073709551615."), capacityReading{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseVMStat(tc.input, 1024*16384); got != tc.want {
				t.Errorf("parseVMStat() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
