// Package serverstatus generate the server system status
package serverstatus

import (
	"fmt"
	"strings"

	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/disk"
	"github.com/shirou/gopsutil/v3/host"
	"github.com/shirou/gopsutil/v3/mem"
)

// Snapshot contains both legacy percentage values and byte counters needed by
// panels that display memory, swap, and disk totals.
type Snapshot struct {
	CPU         float64
	MemPercent  float64
	DiskPercent float64
	MemTotal    uint64
	MemUsed     uint64
	SwapTotal   uint64
	SwapUsed    uint64
	DiskTotal   uint64
	DiskUsed    uint64
	Uptime      uint64
}

// Collect gathers the system metrics used by node status reports.
func Collect() (Snapshot, error) {
	var result Snapshot
	var failures []string

	cpuPercent, err := cpu.Percent(0, false)
	if len(cpuPercent) > 0 && err == nil {
		result.CPU = cpuPercent[0]
	} else {
		failures = append(failures, fmt.Sprintf("get cpu usage failed: %v", err))
	}

	memUsage, err := mem.VirtualMemory()
	if err != nil {
		failures = append(failures, fmt.Sprintf("get mem usage failed: %v", err))
	} else {
		result.MemPercent = memUsage.UsedPercent
		result.MemTotal = memUsage.Total
		result.MemUsed = memUsage.Used
		result.SwapTotal = memUsage.SwapTotal
		if memUsage.SwapTotal >= memUsage.SwapFree {
			result.SwapUsed = memUsage.SwapTotal - memUsage.SwapFree
		}
	}
	if swapUsage, swapErr := mem.SwapMemory(); swapErr == nil {
		result.SwapTotal = swapUsage.Total
		result.SwapUsed = swapUsage.Used
	} else if result.SwapTotal > 0 {
		failures = append(failures, fmt.Sprintf("get swap usage failed: %v", swapErr))
	}

	diskUsage, err := disk.Usage("/")
	if err != nil {
		failures = append(failures, fmt.Sprintf("get disk usage failed: %v", err))
	} else {
		result.DiskPercent = diskUsage.UsedPercent
		result.DiskTotal = diskUsage.Total
		result.DiskUsed = diskUsage.Used
	}

	uptime, err := host.Uptime()
	if err != nil {
		failures = append(failures, fmt.Sprintf("get uptime failed: %v", err))
	} else {
		result.Uptime = uptime
	}

	if len(failures) > 0 {
		return result, fmt.Errorf("%s", strings.Join(failures, "; "))
	}
	return result, nil
}

// GetSystemInfo get the system info of a given periodic
func GetSystemInfo() (Cpu float64, Mem float64, Disk float64, Uptime uint64, err error) {
	snapshot, err := Collect()
	return snapshot.CPU, snapshot.MemPercent, snapshot.DiskPercent, snapshot.Uptime, err
}
