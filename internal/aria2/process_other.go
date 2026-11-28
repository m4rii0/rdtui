//go:build !windows && (!linux || android) && (!darwin || ios)

package aria2

import "os/exec"

type execProcess struct{ cmd *exec.Cmd }

func newExecProcess(binaryPath string, args []string) (process, error) {
	return &execProcess{cmd: exec.Command(binaryPath, args...)}, nil
}

func (p *execProcess) Start() error { return p.cmd.Start() }
func (p *execProcess) Wait() error  { return p.cmd.Wait() }
func (p *execProcess) Kill() error  { return p.cmd.Process.Kill() }
