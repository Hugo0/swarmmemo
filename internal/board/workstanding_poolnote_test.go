package board

import (
	"strings"
	"testing"
)

func TestPoolShortNoteNamesLapse(t *testing.T) {
	p := &WorkStanding{}
	p.BlockedBy = StandingBlockedPool
	if note := p.blockedNote(); !strings.Contains(note, "lapses") {
		t.Fatalf("pool_short note omits the lapse route: %q", note)
	}
}
