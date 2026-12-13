//go:build reviewclock

package proposal

import (
	"os"
	"time"
)

// Only test builds freeze proposal time. Identity and signature checks use real time.
func init() {
	reviewNow = func() time.Time {
		data, err := os.ReadFile("review.clock")
		if err != nil {
			panic(err)
		}
		now, err := time.Parse(time.RFC3339Nano, string(data))
		if err != nil {
			panic(err)
		}
		return now
	}
}
