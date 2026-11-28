//go:build !ios

package aria2

import (
	"errors"

	"golang.org/x/sys/unix"
)

func waitForLauncherExit(pid int) error {
	queue, err := unix.Kqueue()
	if err != nil {
		return err
	}
	unix.CloseOnExec(queue)
	defer unix.Close(queue)
	var change unix.Kevent_t
	unix.SetKevent(&change, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	change.Fflags = unix.NOTE_EXIT
	if _, err := unix.Kevent(queue, []unix.Kevent_t{change}, nil, nil); err != nil {
		// An already-exited child may no longer accept registration.
		if errors.Is(err, unix.ESRCH) {
			return nil
		}
		return err
	}
	var event [1]unix.Kevent_t
	for {
		_, err := unix.Kevent(queue, nil, event[:], nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func liveGroupMember(group, _ int) (int, error) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", group)
	if err != nil {
		return 0, err
	}
	const zombie = 5 // SZOMB in sys/proc.h.
	for _, proc := range processes {
		if proc.Proc.P_pid != int32(group) && proc.Proc.P_stat != zombie {
			return int(proc.Proc.P_pid), nil
		}
	}
	return 0, nil
}
