package observer

import (
	"testing"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"1024": 1024, "128Mi": 128 << 20, "2Gi": 2 << 30, "64K": 64 << 10} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("%q: got %d, %v", in, got, err)
		}
	}
	if _, err := parseSize("lots"); err == nil {
		t.Error("garbage must fail")
	}
}

// The caps on recorded values come from the environment (the chart's
// observer.limits); unset ones keep their defaults.
func TestLimitsFromEnv(t *testing.T) {
	t.Setenv("OBSERVER_LIMIT_TOOL_NAME_BYTES", "128")
	t.Setenv("OBSERVER_LIMIT_TEXT_BYTES", "2048")
	l := limitsFromEnv()
	d := events.DefaultLimits
	if l.ToolNameBytes != 128 || l.TextBytes != 2048 || l.Tools != d.Tools || l.ToolListBytes != d.ToolListBytes || l.HeaderValueBytes != d.HeaderValueBytes {
		t.Fatalf("limits %+v", l)
	}
}
