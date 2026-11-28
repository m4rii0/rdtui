//go:build (linux && !android) || (darwin && !ios)

package aria2

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type execProcess struct {
	cmd   *exec.Cmd
	mu    sync.Mutex
	group int
}

func newExecProcess(binaryPath string, args []string) (process, error) {
	cmd := exec.Command(binaryPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return &execProcess{cmd: cmd}, nil
}

func (p *execProcess) Start() error {
	if err := p.cmd.Start(); err != nil {
		return err
	}
	p.group = p.cmd.Process.Pid
	return nil
}

func (p *execProcess) Wait() error {
	// Observe the launcher's exit without reaping it: its reserved PID keeps
	// this group identity safe for Kill even if the launcher exits first.
	group := p.group
	err := waitForLauncherExit(group)
	if err == nil {
		err = waitForProcessGroup(group, liveGroupMember)
	}
	if err != nil {
		err = errors.Join(err, p.Kill())
	}
	p.mu.Lock()
	p.group = 0
	p.mu.Unlock()
	waitErr := p.cmd.Wait()
	if err == nil {
		return waitErr
	}
	return errors.Join(err, waitErr)
}

func waitForProcessGroup(group int, scan func(group, witness int) (int, error)) error {
	// A group census is not atomic: a member can fork and exit while the
	// scan passes it and miss the new member. Keep the launcher unreaped
	// through a second full scan after the first seemingly empty one.
	member, empty := 0, false
	for {
		var err error
		member, err = scan(group, member)
		if err != nil || (empty && member == 0) {
			return err
		}
		empty = member == 0
		time.Sleep(25 * time.Millisecond)
	}
}

func (p *execProcess) Kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.group == 0 {
		return nil
	}
	if err := unix.Kill(-p.group, unix.SIGKILL); !errors.Is(err, unix.ESRCH) {
		return err
	}
	return nil
}
