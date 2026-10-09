package dashboard

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

const resourceSampleTTL = 5 * time.Second

// ResourceUsage describes this backend process, not the host or deployed applications.
// CPU is measured against one core (100%); RSS is resident memory, not Go heap size.
// Missing metrics stay null on unsupported platforms or collection failures.
type ResourceUsage struct {
	CPUPercent            *float64  `json:"cpu_percent"`
	CPUPending            bool      `json:"cpu_pending"`
	MemoryRSSBytes        *float64  `json:"memory_rss_bytes"`
	SampledAt             time.Time `json:"sampled_at"`
	SampleIntervalSeconds float64   `json:"sample_interval_seconds"`
}

type resourceSampler struct {
	mu          sync.Mutex
	gatherer    prometheus.Gatherer
	now         func() time.Time
	cached      ResourceUsage
	previousCPU *float64
	previousAt  time.Time
}

func newResourceSampler() *resourceSampler {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	sampler := &resourceSampler{gatherer: registry, now: time.Now}
	sampler.sample() // Establish a baseline without blocking the first HTTP request.
	return sampler
}

func (s *resourceSampler) sample() ResourceUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if !s.cached.SampledAt.IsZero() && now.Sub(s.cached.SampledAt) >= 0 && now.Sub(s.cached.SampledAt) < resourceSampleTTL {
		return s.cached
	}

	result := ResourceUsage{SampledAt: now}
	// Gather can return partial metrics alongside an error; preserve available values.
	metrics, _ := s.gatherer.Gather()
	var cpu *float64
	for _, family := range metrics {
		if len(family.Metric) == 0 {
			continue
		}
		metric := family.Metric[0]
		switch family.GetName() {
		case "process_cpu_seconds_total":
			if metric.Counter != nil {
				value := metric.Counter.GetValue()
				cpu = &value
			}
		case "process_resident_memory_bytes":
			if metric.Gauge != nil {
				value := metric.Gauge.GetValue()
				result.MemoryRSSBytes = &value
			}
		}
	}
	if cpu != nil {
		elapsed := now.Sub(s.previousAt).Seconds()
		if s.previousCPU != nil && elapsed > 0 && *cpu >= *s.previousCPU {
			value := (*cpu - *s.previousCPU) / elapsed * 100
			result.CPUPercent = &value
			result.SampleIntervalSeconds = elapsed
		} else {
			result.CPUPending = true
		}
		s.previousAt = now
	}
	s.previousCPU = cpu
	s.cached = result
	return result
}
