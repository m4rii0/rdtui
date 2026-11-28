//go:build !android

package aria2

import "testing"

func TestLinuxProcessLivenessIncludesWorkerThreads(t *testing.T) {
	for _, tc := range []struct {
		name, stat string
		live       bool
	}{
		{name: "sleeping leader", stat: "41 (worker) S 1 41 41 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0", live: true},
		{name: "zombie leader with workers", stat: "41 (worker ) pool) Z 1 41 41 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 3 0", live: true},
		{name: "zombie without workers", stat: "41 (worker) Z 1 41 41 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0"},
		{name: "dead without workers", stat: "41 (worker) X 1 41 41 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 0 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if live, err := liveProcStat(41, []byte(tc.stat)); err != nil || live != tc.live {
				t.Fatalf("process live=%v, err=%v; want %v", live, err, tc.live)
			}
		})
	}
}
