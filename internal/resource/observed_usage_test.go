package resource

import "testing"

func TestParseDockerStats(t *testing.T) {
	tests := []struct {
		name string
		json string
		cpu  int64
		mem  int64
	}{
		{"fractional cores and IEC memory", `{"CPUPerc":"12.34%","MemUsage":"1.5MiB / 128MiB"}`, 123, 1572864},
		{"Docker CLI sampled output", `{"CPUPerc":"24.95%","MemUsage":"33.09MiB / 256MiB"}`, 250, 34697380},
		{"multiple cores and SI memory", `{"CPUPerc":"205.0%","MemUsage":"2.5 MB / 128 MB"}`, 2050, 2500000},
		{"bytes", `{"CPUPerc":"0.00%","MemUsage":"64B / 128MiB"}`, 0, 64},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			usage, err := ParseDockerStats([]byte(test.json))
			if err != nil {
				t.Fatal(err)
			}
			if usage.PeakCPUMillicores != test.cpu || usage.PeakMemoryBytes != test.mem || usage.Samples != 1 {
				t.Fatalf("unexpected usage: %+v", usage)
			}
		})
	}
}

func TestParseDockerStatsRejectsMalformedValues(t *testing.T) {
	for _, input := range []string{
		`{`,
		`{"CPUPerc":"NaN%","MemUsage":"1MiB / 128MiB"}`,
		`{"CPUPerc":"1%","MemUsage":"1QQ / 128MiB"}`,
		`{"CPUPerc":"1%","MemUsage":"1MiB"}`,
		`{"MemUsage":"1MiB / 128MiB"}`,
	} {
		if _, err := ParseDockerStats([]byte(input)); err == nil {
			t.Fatalf("ParseDockerStats(%s) succeeded", input)
		}
	}
}

func TestObservedUsageAccumulatesPeaksAndSamples(t *testing.T) {
	var total ObservedUsage
	total.Observe(ObservedUsage{PeakCPUMillicores: 250, PeakMemoryBytes: 1024, Samples: 1})
	total.Observe(ObservedUsage{PeakCPUMillicores: 100, PeakMemoryBytes: 2048, Samples: 1})
	if total.PeakCPUMillicores != 250 || total.PeakMemoryBytes != 2048 || total.Samples != 2 {
		t.Fatalf("unexpected peak: %+v", total)
	}
}
