//go:build windows

package main

import (
	"context"
	"os/exec"
	"time"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"golang.org/x/sys/windows"
)

const jobObjectMsgActiveProcessZero = 4

type jobObjectAssociateCompletionPort struct {
	completionKey  windows.Handle
	completionPort windows.Handle
}

// watchProcessTree attaches cmd to a Windows Job Object with an I/O completion
// port so cleanup terminates the entire process tree atomically and waits for
// every descendant to exit (releasing handles to t.TempDir) before returning.
func watchProcessTree(cmd *exec.Cmd, cancel context.CancelFunc) func() {
	job, iocp, ok := attachProcessJob(cmd.Process.Pid)
	return func() {
		if ok {
			_ = windows.TerminateJobObject(job, 1)
		} else {
			_ = clitest.KillTestProcessTree(cmd)
		}
		cancel()
		_ = cmd.Wait()
		if ok {
			waitJobEmpty(iocp, 10*time.Second)
			_ = windows.CloseHandle(iocp)
			_ = windows.CloseHandle(job)
		}
	}
}

func attachProcessJob(pid int) (job, iocp windows.Handle, ok bool) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, 0, false
	}
	iocp, err = windows.CreateIoCompletionPort(windows.InvalidHandle, 0, 0, 1)
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0, 0, false
	}
	if !configureJob(job, iocp) || !assignPIDToJob(job, pid) {
		_ = windows.CloseHandle(iocp)
		_ = windows.CloseHandle(job)
		return 0, 0, false
	}
	return job, iocp, true
}

func configureJob(job, iocp windows.Handle) bool {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		return false
	}
	assoc := jobObjectAssociateCompletionPort{completionKey: job, completionPort: iocp}
	_, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectAssociateCompletionPortInformation,
		uintptr(unsafe.Pointer(&assoc)),
		uint32(unsafe.Sizeof(assoc)),
	)
	return err == nil
}

func assignPIDToJob(job windows.Handle, pid int) bool {
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(proc)
	return windows.AssignProcessToJobObject(job, proc) == nil
}

func waitJobEmpty(iocp windows.Handle, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return
		}
		ms := uint32(max(remaining.Milliseconds(), 1))
		var msg uint32
		var key uintptr
		var ov *windows.Overlapped
		if err := windows.GetQueuedCompletionStatus(iocp, &msg, &key, &ov, ms); err != nil {
			return
		}
		if msg == jobObjectMsgActiveProcessZero {
			return
		}
	}
}
