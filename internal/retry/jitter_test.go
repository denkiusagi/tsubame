package retry

import (
	"testing"
	"time"
)

func TestJitterStaysWithinTwentyPercent(t *testing.T) {
	base := 10 * time.Second
	for i := 0; i < 100; i++ {
		got := Jitter(base)
		if got < 8*time.Second || got > 12*time.Second {
			t.Fatalf("jittered delay %s outside expected range", got)
		}
	}
}
