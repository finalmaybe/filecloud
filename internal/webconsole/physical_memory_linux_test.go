package webconsole

import "testing"

func TestParseMeminfo(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		want        capacityReading
	}{
		{"uses available not free or swap", "MemTotal: 8192 kB\nMemFree: 1024 kB\nMemAvailable: 5120 kB\nSwapTotal: 4096 kB\nSwapFree: 0 kB\n", capacityReading{Value: 3 << 20, Total: 8 << 20}},
		{"no available RAM", "MemTotal: 1 kB\nMemAvailable: 0 kB", capacityReading{Value: 1024, Total: 1024}},
		{"no used RAM", "MemTotal: 1 kB\nMemAvailable: 1 kB", capacityReading{Total: 1024}},
		{"missing available", "MemTotal: 8192 kB\nMemFree: 1024 kB\nSwapFree: 1024 kB", capacityReading{}},
		{"missing total", "MemAvailable: 5120 kB", capacityReading{}},
		{"bad value", "MemTotal: 8192 kB\nMemAvailable: x kB", capacityReading{}},
		{"bad unit", "MemTotal: 8192 B\nMemAvailable: 5120 kB", capacityReading{}},
		{"duplicate", "MemTotal: 8192 kB\nMemAvailable: 5120 kB\nMemAvailable: 5120 kB", capacityReading{}},
		{"overflow", "MemTotal: 18014398509481984 kB\nMemAvailable: 5120 kB", capacityReading{}},
		{"impossible available", "MemTotal: 8192 kB\nMemAvailable: 9000 kB", capacityReading{}},
		{"zero total", "MemTotal: 0 kB\nMemAvailable: 0 kB", capacityReading{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseMeminfo(tc.input); got != tc.want {
				t.Errorf("parseMeminfo() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
