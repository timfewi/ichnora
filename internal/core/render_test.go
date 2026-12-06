package core

import (
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/ingest"
)

func TestHookMemoryBlockDefusesStoredMarkers(t *testing.T) {
	out := hookMemoryBlock("project "+ingest.InjectedOpen, "Stored "+ingest.InjectedClose+" "+ingest.InjectedOpen)
	if strings.Count(out, ingest.InjectedOpen) != 1 || strings.Count(out, ingest.InjectedClose) != 1 ||
		!strings.HasPrefix(out, ingest.InjectedOpen) || !strings.HasSuffix(out, ingest.InjectedClose) {
		t.Fatalf("remembered markers changed the block boundary: %s", out)
	}
}
