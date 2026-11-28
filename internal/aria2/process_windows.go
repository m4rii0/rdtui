package aria2

import (
	"fmt"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// PROC_THREAD_ATTRIBUTE_JOB_LIST assigns the new process to the job before
// any launcher code runs, so package-manager shims cannot leave aria2 behind.
const jobListAttribute = 0x0002000D

type execProcess struct {
	image, command *uint16
	handle         windows.Handle
	mu             sync.Mutex
	job            windows.Handle
}

func newExecProcess(binaryPath string, args []string) (process, error) {
	image, err := windows.UTF16PtrFromString(binaryPath)
	if err != nil {
		return nil, err
	}
	command, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{binaryPath}, args...)))
	if err != nil {
		return nil, err
	}
	return &execProcess{image: image, command: command}, nil
}

func (p *execProcess) Start() error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	if err := p.start(job); err != nil {
		_ = windows.CloseHandle(job)
		return err
	}
	p.job = job
	return nil
}

func (p *execProcess) start(job windows.Handle) error {
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return err
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return err
	}
	defer attrs.Delete()
	if err := attrs.Update(jobListAttribute, unsafe.Pointer(&job), unsafe.Sizeof(job)); err != nil {
		return err
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	var info windows.ProcessInformation
	if err := windows.CreateProcess(p.image, p.command, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_NO_WINDOW, nil, nil, &startup.StartupInfo, &info); err != nil {
		return err
	}
	p.handle = info.Process
	_ = windows.CloseHandle(info.Thread)
	return nil
}

// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION from winnt.h.
type jobAccounting struct {
	userTime, kernelTime, periodUserTime, periodKernelTime           int64
	pageFaults, totalProcesses, activeProcesses, terminatedProcesses uint32
}

func (p *execProcess) waitForJob() error {
	// A job handle only becomes signaled in particular termination cases.
	// ActiveProcesses covers both natural child exit and TerminateJobObject.
	for {
		var accounting jobAccounting
		if err := windows.QueryInformationJobObject(p.job, windows.JobObjectBasicAccountingInformation,
			uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil); err != nil {
			return fmt.Errorf("query aria2 job: %w", err)
		}
		if accounting.activeProcesses == 0 {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (p *execProcess) Wait() error {
	defer windows.CloseHandle(p.handle)
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		_ = windows.CloseHandle(p.job)
		p.job = 0
	}()
	status, err := windows.WaitForSingleObject(p.handle, windows.INFINITE)
	if err != nil {
		return err
	}
	if status != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("wait for aria2 process: unexpected status %d", status)
	}
	if err := p.waitForJob(); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p.handle, &code); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("aria2 process exited with code %d", code)
	}
	return nil
}

func (p *execProcess) Kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.job == 0 {
		return nil
	}
	return windows.TerminateJobObject(p.job, 1)
}
