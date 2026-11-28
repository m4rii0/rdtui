//go:build (linux && !android) || (darwin && !ios)

package aria2

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

func TestWaitForProcessGroupConfirmsEmptyAfterHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const group = 100
		members := []int{101, 0, 102, 0, 0}
		witnesses := []int{0, 101, 0, 102, 0}
		scans := 0
		err := waitForProcessGroup(group, func(pgid, witness int) (int, error) {
			if scans >= len(members) {
				t.Fatal("group scan continued after confirmed emptiness")
			}
			if pgid != group || witness != witnesses[scans] {
				t.Fatalf("scan %d: group=%d witness=%d, want %d %d", scans, pgid, witness, group, witnesses[scans])
			}
			scans++
			return members[scans-1], nil
		})
		if err != nil || scans != len(members) {
			t.Fatalf("wait returned after %d scans: %v", scans, err)
		}
	})
}

func TestExecProcessStopsLauncherAndDescendant(t *testing.T) {
	for _, kill := range []bool{false, true} {
		name := "exited-launcher-then-child-exit"
		if kill {
			name = "exited-launcher-then-kill"
		}
		t.Run(name, func(t *testing.T) {
			// Redirect all child streams, so inherited pipes cannot stand in for
			// ownership of the real descendant after the shell returns.
			pidFile := filepath.Join(t.TempDir(), "child")
			proc, err := newExecProcess("/bin/sh", []string{"-c", `sleep 60 </dev/null >/dev/null 2>&1 & printf '%s' "$!" >"$1"`, "launcher", pidFile})
			if err != nil {
				t.Fatal(err)
			}
			if err := proc.Start(); err != nil {
				t.Fatal(err)
			}
			var done chan error
			t.Cleanup(func() {
				_ = proc.Kill()
				if done == nil {
					_ = proc.Wait()
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			group := proc.(*execProcess).cmd.Process.Pid
			launcher := make(chan error, 1)
			go func() { launcher <- waitForLauncherExit(group) }()
			select {
			case err := <-launcher:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("launcher did not exit independently of the child")
			}
			data, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(string(data))
			if err != nil || pid <= 0 {
				t.Fatalf("invalid child pid: %q (%v)", data, err)
			}
			t.Cleanup(func() {
				// Also clean up a child left behind by a failed group kill.
				if pgid, err := unix.Getpgid(pid); err == nil && pgid == group {
					_ = unix.Kill(pid, unix.SIGKILL)
				}
			})
			done = make(chan error, 1)
			go func() { done <- proc.Wait() }()
			select {
			case err := <-done:
				t.Fatalf("process wait returned before the child stopped: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			if kill {
				err = proc.Kill()
			} else {
				err = unix.Kill(pid, unix.SIGTERM)
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("process group did not stop")
			}
			if member, err := liveGroupMember(group, pid); err != nil || member != 0 {
				t.Fatalf("left a live descendant: pid=%d, err=%v", member, err)
			}
		})
	}
}

func TestExecProcessDoesNotWaitForDescendantZombieReaper(t *testing.T) {
	proc, err := newExecProcess("/bin/sh", []string{"-c", "read arg; exit 0"})
	if err != nil {
		t.Fatal(err)
	}
	launcher := proc.(*execProcess)
	stdin, err := launcher.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	if err := launcher.Start(); err != nil {
		t.Fatal(err)
	}
	var result chan error
	defer func() {
		_ = launcher.Kill()
		if result == nil {
			_ = launcher.Wait()
		}
	}()
	zombie := exec.Command("/bin/sh", "-c", "exit 0")
	zombie.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: launcher.group}
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := zombie.Wait(); err != nil {
			t.Errorf("reap descendant: %v", err)
		}
	}()
	if err := waitForLauncherExit(zombie.Process.Pid); err != nil {
		t.Fatal(err)
	}
	// Let the launcher exit while the group still contains an unreaped
	// member. This is independent of how quickly the workstation reaps orphans.
	if err := stdin.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	result = make(chan error, 1)
	go func() { result <- launcher.Wait() }()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("process wait depended on reaping an already-dead group member")
	}
}
