package retry

import (
	"math/rand"
	"time"
)

// Jitter spreads reconnect attempts over a range of roughly 80–120%.
func Jitter(delay time.Duration) time.Duration {
	spread := delay / 5
	if spread <= 0 {
		return delay
	}
	return delay - spread + time.Duration(rand.Int63n(int64(2*spread)+1))
}
