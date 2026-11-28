//go:build !android

package aria2

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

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
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return liveProcStat(pid, stat)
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
			if err != nil {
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

func liveProcStat(pid int, stat []byte) (bool, error) {
	// The process name is parenthesized and may itself contain ')'.
	end := bytes.LastIndex(stat, []byte(") ")) + 2
	if end < 2 || end == len(stat) {
		return false, fmt.Errorf("invalid process status for pid %d", pid)
	}
	tail := stat[end:]
	if tail[0] != 'Z' && tail[0] != 'X' {
		return true, nil
	}
	// The leader may be a zombie even while other threads are alive. Only
	// disregard it once it cannot do any work, regardless of when it is reaped.
	field := 3 // state
	for value := range bytes.FieldsSeq(tail) {
		if field == 20 { // num_threads
			if threads, err := strconv.Atoi(string(value)); err == nil && threads >= 0 {
				return threads > 1, nil
			}
			break
		}
		field++
	}
	return false, fmt.Errorf("invalid thread count in process status for pid %d", pid)
}
