package processfixture

import (
	"errors"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var performanceAPI = windows.NewLazySystemDLL("kernel32.dll")

func counterNS() (int64, error) {
	var ticks, frequency int64
	ok, _, err := performanceAPI.NewProc("QueryPerformanceFrequency").Call(uintptr(unsafe.Pointer(&frequency)))
	if ok == 0 {
		return 0, err
	}
	ok, _, err = performanceAPI.NewProc("QueryPerformanceCounter").Call(uintptr(unsafe.Pointer(&ticks)))
	if ok == 0 {
		return 0, err
	}
	if frequency <= 0 || frequency > 1_000_000_000 || ticks < 0 || ticks/frequency > 9_223_372_036 {
		return 0, errors.New("原生单调计数超界")
	}
	return ticks/frequency*1_000_000_000 + ticks%frequency*1_000_000_000/frequency, nil
}

func ConfigureCommand(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

func spawnDescendant(string) (int, error) {
	return 0, errors.New("Windows 后代仅由受信宿主在原 Job 中登记创建")
}

func parentDenied(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_VM_READ|windows.PROCESS_DUP_HANDLE, false, uint32(pid))
	if err == nil {
		windows.CloseHandle(h)
	}
	return err != nil
}

func transportDenied(name string) bool {
	p, err := windows.UTF16PtrFromString("\\\\.\\pipe\\sovra-" + name)
	if err != nil {
		return true
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if err == nil {
		windows.CloseHandle(h)
	}
	return err != nil
}
