//go:build !android

package aria2

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func waitForLauncherExit(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func liveGroupMember(group, witness int) (int, error) {
	memberAlive := func(pid int, name string) (bool, error) {
		pgid, err := unix.Getpgid(pid)
		if errors.Is(err, unix.ESRCH) {
			return false, nil
		}
		if err != nil || pgid != group {
			return false, err
		}
		stat, err := os.ReadFile("/proc/" + name + "/stat")
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		// The process name is parenthesized and may itself contain ')'.
		_, tail, ok := strings.CutLast(string(stat), ") ")
		if !ok || len(tail) == 0 {
			return false, fmt.Errorf("invalid process status for pid %d", pid)
		}
		// Orphaned descendants can stay zombies indefinitely if PID 1 does
		// not reap them, but they can no longer touch the staged download.
		return tail[0] != 'Z' && tail[0] != 'X', nil
	}
	if witness != 0 {
		if alive, err := memberAlive(witness, strconv.Itoa(witness)); err != nil || alive {
			return witness, err
		}
	}
	dir, err := os.Open("/proc")
	if err != nil {
		return 0, err
	}
	defer func() { _ = dir.Close() }()
	for {
		names, readErr := dir.Readdirnames(64)
		for _, name := range names {
			pid, err := strconv.Atoi(name)
			if err != nil || pid == group {
				continue
			}
			if alive, err := memberAlive(pid, name); err != nil || alive {
				return pid, err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return 0, nil
		}
		if readErr != nil {
			return 0, readErr
		}
	}
}
