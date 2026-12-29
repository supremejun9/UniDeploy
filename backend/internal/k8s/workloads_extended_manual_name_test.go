package k8s

import (
	"strings"
	"testing"
	"time"
)

func TestBuildManualCronJobNameUniqueAndWithin63Chars(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 20, 30, 0, time.UTC)
	seen := make(map[string]struct{}, 32)
	for i := 0; i < 32; i++ {
		name := buildManualCronJobName("report-sync", now)
		if len(name) > maxCronJobManualNameLen {
			t.Fatalf("manual job name exceeds 63 chars: %d (%s)", len(name), name)
		}
		if !strings.HasPrefix(name, "report-sync-manual-") {
			t.Fatalf("unexpected manual job name prefix: %s", name)
		}
		if _, dup := seen[name]; dup {
			t.Fatalf("duplicate manual job name generated in same second: %s", name)
		}
		seen[name] = struct{}{}
	}

	longCron := strings.Repeat("a", 63)
	longJob := buildManualCronJobName(longCron, now)
	if len(longJob) > 63 {
		t.Fatalf("expected truncated manual job name <= 63 chars, got %d (%s)", len(longJob), longJob)
	}
	if strings.Contains(longJob, "--manual-") {
		t.Fatalf("unexpected double hyphen in truncated manual job name: %s", longJob)
	}
}
