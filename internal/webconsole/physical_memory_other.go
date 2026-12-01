//go:build !linux && !darwin && !windows

package webconsole

import "context"

func readPhysicalMemory(context.Context) capacityReading { return capacityReading{} }
