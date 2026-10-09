package dashboard

import (
	"encoding/json"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestResourceSamplerRatesAndCache(t *testing.T) {
	registry := prometheus.NewRegistry()
	cpu := prometheus.NewCounter(prometheus.CounterOpts{Name: "process_cpu_seconds_total", Help: "test"})
	memory := prometheus.NewGauge(prometheus.GaugeOpts{Name: "process_resident_memory_bytes", Help: "test"})
	registry.MustRegister(cpu, memory)
	now := time.Unix(100, 0)
	sampler := &resourceSampler{gatherer: registry, now: func() time.Time { return now }}
	cpu.Add(10)
	memory.Set(64 * 1024 * 1024)
	first := sampler.sample()
	if first.CPUPercent != nil || !first.CPUPending || first.MemoryRSSBytes == nil || *first.MemoryRSSBytes != 64*1024*1024 {
		t.Fatalf("invalid initial sample: %+v", first)
	}
	now = now.Add(10 * time.Second)
	cpu.Add(2.5)
	memory.Set(128 * 1024 * 1024)
	second := sampler.sample()
	if second.CPUPercent == nil || *second.CPUPercent != 25 || second.CPUPending || second.SampleIntervalSeconds != 10 {
		t.Fatalf("expected 25%% CPU across 10 seconds: %+v", second)
	}
	if second.MemoryRSSBytes == nil || *second.MemoryRSSBytes != 128*1024*1024 {
		t.Fatal("RSS must use current resident memory")
	}
	now = now.Add(time.Second)
	cpu.Add(15)
	cached := sampler.sample()
	if cached.SampledAt != second.SampledAt || *cached.CPUPercent != 25 {
		t.Fatal("requests within the TTL should share a sample")
	}
	now = now.Add(9 * time.Second)
	multiCore := sampler.sample()
	if multiCore.CPUPercent == nil || *multiCore.CPUPercent != 150 {
		t.Fatal("CPU usage above one core must not be clamped to 100%")
	}
	now = now.Add(10 * time.Second)
	idle := sampler.sample()
	if idle.CPUPercent == nil || *idle.CPUPercent != 0 {
		t.Fatal("idle CPU must be zero, not unavailable")
	}
}

func TestResourceSamplerMissingMetricsAndRecovery(t *testing.T) {
	registry := prometheus.NewRegistry()
	cpu := prometheus.NewCounter(prometheus.CounterOpts{Name: "process_cpu_seconds_total", Help: "test"})
	now := time.Unix(100, 0)
	sampler := &resourceSampler{gatherer: registry, now: func() time.Time { return now }}
	missing := sampler.sample()
	if missing.CPUPercent != nil || missing.MemoryRSSBytes != nil || missing.CPUPending {
		t.Fatal("missing metrics should remain unavailable")
	}
	encoded, err := json.Marshal(missing)
	if err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	if err := json.Unmarshal(encoded, &response); err != nil {
		t.Fatal(err)
	}
	if response["cpu_percent"] != nil || response["memory_rss_bytes"] != nil {
		t.Fatal("unavailable metrics should serialize as null")
	}
	registry.MustRegister(cpu)
	now = now.Add(10 * time.Second)
	if !sampler.sample().CPUPending {
		t.Fatal("recovery needs a fresh CPU baseline")
	}
	now = now.Add(10 * time.Second)
	cpu.Add(1)
	if result := sampler.sample(); result.CPUPercent == nil || *result.CPUPercent != 10 {
		t.Fatal("CPU should recover independently of unavailable memory")
	}
	registry.Unregister(cpu)
	now = now.Add(10 * time.Second)
	if result := sampler.sample(); result.CPUPercent != nil {
		t.Fatal("do not reuse stale CPU")
	}
	registry.MustRegister(cpu)
	now = now.Add(10 * time.Second)
	if !sampler.sample().CPUPending {
		t.Fatal("recovery after failure needs a new baseline")
	}
}

func TestProcessResourceSampler(t *testing.T) {
	sampler := newResourceSampler()
	result := sampler.sample()
	if result.SampledAt.IsZero() {
		t.Fatal("missing sample timestamp")
	}
	if runtime.GOOS == "linux" && (result.MemoryRSSBytes == nil || *result.MemoryRSSBytes <= 0) {
		t.Fatal("Linux process collector should return current RSS")
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); sampler.sample() }()
	}
	wg.Wait()
}
