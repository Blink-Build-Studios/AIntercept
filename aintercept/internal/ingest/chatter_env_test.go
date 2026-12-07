package ingest

import (
	"slices"
	"testing"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/refresh"
)

func TestChatterFromEnv(t *testing.T) {
	for _, c := range []struct {
		days        int
		env         map[string]string
		n           int
		kinds       []string
		ok          bool
		description string
	}{
		{15, nil, 0, refresh.DefaultChatterKinds, true, "unset: off, the default channels"},
		{30, map[string]string{"WORKER_RETENTION_CHATTER_DAYS": "3"}, 3, refresh.DefaultChatterKinds, true, "on"},
		{0, map[string]string{"WORKER_RETENTION_CHATTER_DAYS": "3"}, 3, refresh.DefaultChatterKinds, true, "facts kept forever"},
		{30, map[string]string{"WORKER_RETENTION_CHATTER_DAYS": "3", "WORKER_RETENTION_CHATTER_KINDS": " analytics, ,config "}, 3,
			[]string{"analytics", "config"}, true, "channels named"},
		{3, map[string]string{"WORKER_RETENTION_CHATTER_DAYS": "3"}, 0, nil, false, "not less than retention"},
		{30, map[string]string{"WORKER_RETENTION_CHATTER_DAYS": "-1"}, 0, nil, false, "negative"},
		{30, map[string]string{"WORKER_RETENTION_CHATTER_DAYS": "x"}, 0, nil, false, "not a number"},
		{30, map[string]string{"WORKER_RETENTION_CHATTER_DAYS": "3", "WORKER_RETENTION_CHATTER_KINDS": "analytics,model"}, 0, nil, false, "model"},
		{30, map[string]string{"WORKER_RETENTION_CHATTER_DAYS": "3", "WORKER_RETENTION_CHATTER_KINDS": " , "}, 0, nil, false, "no channel"},
	} {
		t.Run(c.description, func(t *testing.T) {
			t.Setenv("WORKER_RETENTION_CHATTER_DAYS", "")
			t.Setenv("WORKER_RETENTION_CHATTER_KINDS", "")
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			n, kinds, err := chatterFromEnv(c.days)
			if (err == nil) != c.ok {
				t.Fatalf("err %v, want ok %v", err, c.ok)
			}
			if c.ok && (n != c.n || !slices.Equal(kinds, c.kinds)) {
				t.Fatalf("%d %v, want %d %v", n, kinds, c.n, c.kinds)
			}
		})
	}
}
