//go:build windows

package devcmd

import (
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	parentJobOnce sync.Once
	parentJob     windows.Handle
)

// TieToParent ties children spawned by this process to a Windows Job Object
// configured with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so they exit when this
// process dies, however it dies.
func TieToParent(*exec.Cmd) {
	tieChildrenToLoop()
}

func tieChildrenToLoop() {
	parentJobOnce.Do(initParentJob)
}

func initParentJob() {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return
	}
	if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		_ = windows.CloseHandle(job)
		return
	}
	// Keep the non-inheritable handle open for the process's lifetime so the
	// kernel closes it — and terminates every child in the job — on exit.
	parentJob = job
}
