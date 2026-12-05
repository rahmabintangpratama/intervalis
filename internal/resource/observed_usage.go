package resource

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ObservedUsage records sampled Docker statistics. Peaks are observations,
// not guarantees that short-lived spikes between samples were captured.
type ObservedUsage struct {
	PeakCPUMillicores int64 `json:"peak_cpu_millicores"`
	PeakMemoryBytes   int64 `json:"peak_memory_bytes"`
	Samples           int   `json:"samples"`
}

func (u ObservedUsage) Validate() bool {
	return u.Samples > 0 && u.Samples <= 1_000_000 && u.PeakCPUMillicores >= 0 && u.PeakMemoryBytes >= 0
}

func (u *ObservedUsage) Observe(sample ObservedUsage) {
	if u == nil || !sample.Validate() {
		return
	}
	if sample.PeakCPUMillicores > u.PeakCPUMillicores {
		u.PeakCPUMillicores = sample.PeakCPUMillicores
	}
	if sample.PeakMemoryBytes > u.PeakMemoryBytes {
		u.PeakMemoryBytes = sample.PeakMemoryBytes
	}
	u.Samples += sample.Samples
}

// ParseDockerStats parses the stable JSON fields emitted by `docker stats
// --format '{{json .}}'`. A parse failure makes that sample unavailable.
func ParseDockerStats(data []byte) (ObservedUsage, error) {
	var row struct {
		CPUPerc  string `json:"CPUPerc"`
		MemUsage string `json:"MemUsage"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return ObservedUsage{}, err
	}
	if row.CPUPerc == "" || row.MemUsage == "" {
		return ObservedUsage{}, errors.New("Docker stats omitted CPU or memory usage")
	}
	cpuText := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(row.CPUPerc), "%"))
	cpuPercent, err := strconv.ParseFloat(cpuText, 64)
	if err != nil || math.IsNaN(cpuPercent) || math.IsInf(cpuPercent, 0) || cpuPercent < 0 || cpuPercent > float64(math.MaxInt64)/10 {
		return ObservedUsage{}, errors.New("Docker stats contains invalid CPU percentage")
	}
	parts := strings.Split(row.MemUsage, "/")
	if len(parts) != 2 {
		return ObservedUsage{}, errors.New("Docker stats contains invalid memory usage")
	}
	memoryBytes, err := parseDockerBytes(parts[0])
	if err != nil {
		return ObservedUsage{}, err
	}
	return ObservedUsage{PeakCPUMillicores: int64(math.Round(cpuPercent * 10)), PeakMemoryBytes: memoryBytes, Samples: 1}, nil
}

func parseDockerBytes(value string) (int64, error) {
	fields := strings.Fields(strings.TrimSpace(value))
	if len(fields) == 1 {
		for index, char := range fields[0] {
			if char < '0' || char > '9' {
				if char == '.' || char == '+' || char == '-' {
					continue
				}
				fields = []string{fields[0][:index], fields[0][index:]}
				break
			}
		}
	}
	if len(fields) != 2 {
		return 0, errors.New("Docker stats contains invalid memory units")
	}
	amount, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(amount) || math.IsInf(amount, 0) || amount < 0 {
		return 0, errors.New("Docker stats contains invalid memory amount")
	}
	unit := strings.ToLower(fields[1])
	multipliers := map[string]float64{
		"b": 1, "bytes": 1,
		"kb": 1_000, "mb": 1_000_000, "gb": 1_000_000_000, "tb": 1_000_000_000_000,
		"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40,
	}
	multiplier, ok := multipliers[unit]
	if !ok || amount*multiplier > float64(math.MaxInt64) {
		return 0, fmt.Errorf("Docker stats contains unsupported memory unit %q", fields[1])
	}
	return int64(math.Round(amount * multiplier)), nil
}
