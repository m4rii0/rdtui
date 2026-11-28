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
		err = waitForProcessGroup(group)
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

func waitForProcessGroup(group int) error {
	// Only wrappers with descendants need polling; the direct process can
	// be waited on by the kernel without a polling loop.
	for member := 0; ; {
		var err error
		member, err = liveGroupMember(group, member)
		if err != nil || member == 0 {
			return err
		}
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
