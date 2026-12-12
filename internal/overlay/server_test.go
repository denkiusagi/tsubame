package overlay

import "testing"

func TestOverlayOnlyBindsLoopback(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8099", "[::1]:8099", "localhost:8099"} {
		if err := ValidateAddress(addr); err != nil {
			t.Errorf("loopback address %q rejected: %v", addr, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:8099", "192.168.1.8:8099", ":8099"} {
		if err := ValidateAddress(addr); err == nil {
			t.Errorf("non-loopback address %q was accepted", addr)
		}
	}
}
