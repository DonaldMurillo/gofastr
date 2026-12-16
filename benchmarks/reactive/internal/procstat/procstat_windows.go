//go:build windows

package procstat

import (
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var getProcessMemoryInfo = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

// processMemoryCountersEx is PROCESS_MEMORY_COUNTERS_EX.
type processMemoryCountersEx struct {
	Size                       uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

// Of samples the process with this pid.
func Of(pid int) (Sample, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return Sample{}, fmt.Errorf("procstat: open %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	return sample(h)
}

// Self samples the calling process.
func Self() (Sample, error) { return sample(windows.CurrentProcess()) }

func sample(h windows.Handle) (Sample, error) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return Sample{}, fmt.Errorf("procstat: times: %w", err)
	}
	ticks := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	var m processMemoryCountersEx
	m.Size = uint32(unsafe.Sizeof(m))
	if ok, _, err := getProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&m)), uintptr(m.Size)); ok == 0 {
		return Sample{}, fmt.Errorf("procstat: memory: %w", err)
	}
	return Sample{
		CPUSeconds: float64(ticks(kernel)+ticks(user)) / 1e7,
		RSS:        uint64(m.WorkingSetSize),
		PeakRSS:    uint64(m.PeakWorkingSetSize),
		Private:    uint64(m.PrivateUsage),
	}, nil
}

type jobLimit struct{ job windows.Handle }

// LimitMemory puts the process in a new Job Object whose per-process
// committed memory limit is bytes, and reads the limit back to prove the
// OS holds it. Windows fails any allocation past the limit, which the Go
// runtime reports as a fatal out-of-memory error.
func LimitMemory(pid int, bytes uint64) (Limit, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("procstat: create job: %w", err)
	}
	fail := func(step string, err error) (Limit, error) {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("procstat: %s: %w", step, err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
	info.ProcessMemoryLimit = uintptr(bytes)
	size := uint32(unsafe.Sizeof(info))
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), size); err != nil {
		return fail("set job limit", err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fail("open process", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		return fail("assign process", err)
	}
	l := &jobLimit{job}
	var check windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := l.query(&check); err != nil {
		return fail("query job", err)
	}
	if check.ProcessMemoryLimit != uintptr(bytes) || check.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY == 0 {
		return fail("verify job", fmt.Errorf("limit reads back as %d", check.ProcessMemoryLimit))
	}
	return l, nil
}

func (l *jobLimit) query(info *windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION) error {
	return windows.QueryInformationJobObject(l.job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(info)), uint32(unsafe.Sizeof(*info)), nil)
}

func (l *jobLimit) Peak() (uint64, error) {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := l.query(&info); err != nil {
		return 0, err
	}
	return uint64(info.PeakProcessMemoryUsed), nil
}

func (l *jobLimit) Close() error { return windows.CloseHandle(l.job) }

var globalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

// CPUModel names the host processor.
func CPUModel() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.QUERY_VALUE)
	if err != nil {
		return "unknown"
	}
	defer k.Close()
	name, _, err := k.GetStringValue("ProcessorNameString")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(name)
}

// TotalMemory is the host's physical memory in bytes.
func TotalMemory() uint64 {
	var m struct {
		Length, MemoryLoad                        uint32
		TotalPhys, AvailPhys, TotalPageFile       uint64
		AvailPageFile, TotalVirtual, AvailVirtual uint64
		AvailExtendedVirtual                      uint64
	}
	m.Length = uint32(unsafe.Sizeof(m))
	if ok, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); ok == 0 {
		return 0
	}
	return m.TotalPhys
}

var getSystemTimes = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemTimes")

// System reads the machine's CPU time. Kernel time includes idle time.
func System() (Host, error) {
	var idle, kernel, user windows.Filetime
	if ok, _, err := getSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); ok == 0 {
		return Host{}, fmt.Errorf("procstat: system times: %w", err)
	}
	ticks := func(t windows.Filetime) float64 {
		return float64(uint64(t.HighDateTime)<<32|uint64(t.LowDateTime)) / 1e7
	}
	total := ticks(kernel) + ticks(user)
	return Host{BusySeconds: total - ticks(idle), TotalSeconds: total}, nil
}
