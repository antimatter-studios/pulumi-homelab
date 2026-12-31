package transport

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestSlowSessionOpenStillRunsConcurrently measures 40 commands when opening a
// session is slow (60 ms and 2 s) and each command takes 1 second. It prints the
// per-job timeline so the concurrency is visible, not inferred.
func TestSlowSessionOpenStillRunsConcurrently(t *testing.T) {
	for _, openDelay := range []time.Duration{60 * time.Millisecond, 2 * time.Second} {
		t.Run(openDelay.String(), func(t *testing.T) {
			fakeHome(t)
			user, userPEM := newKey(t)
			d := startSSHD(t, user.PublicKey())
			d.openDelay = openDelay
			tr := newT(t, Config{Hops: []Hop{d.hop("chris")}, AgentSocket: startAgent(t, userPEM), HostKeys: []string{d.pin()}, StrictHostKeyChecking: true})
			start := time.Now()
			var wg sync.WaitGroup
			for i := 0; i < 40; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					begin := time.Since(start)
					out, _, code, err := tr.Run(context.Background(), fmt.Sprintf("sleep 1; echo %d", i), nil)
					t.Logf("job %02d start %v end %v code %d out %q err %v", i, begin.Round(time.Millisecond), time.Since(start).Round(time.Millisecond), code, out, err)
					if err != nil || code != 0 {
						t.Errorf("job %02d: code %d err %v", i, code, err)
					}
				}(i)
			}
			wg.Wait()
			t.Logf("total %v maxSessions %d", time.Since(start).Round(time.Millisecond), d.maxSessions.Load())
		})
	}
}
