package runner

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"sovra/internal/protocol"
)

const executableName = "process.exe"

func protectDirectory(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

type nativeTree struct {
	job, process, desktop windows.Handle
	processID             uint32
	creation              windows.Filetime
	closed                bool
	children              []windows.Handle
	childCodes            []int
}

var restrictedToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
var desktopAPI = windows.NewLazySystemDLL("user32.dll")

// 为本次执行创建独立桌面，立即恢复创建线程；不修改现有桌面或其 ACL。
func privateDesktop(name string, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	windowsStationMu.Lock()
	defer windowsStationMu.Unlock()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	old, _, err := desktopAPI.NewProc("GetThreadDesktop").Call(uintptr(windows.GetCurrentThreadId()))
	if old == 0 {
		return 0, err
	}
	label, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	handle, _, err := desktopAPI.NewProc("CreateDesktopW").Call(uintptr(unsafe.Pointer(label)), 0, 0, 0, windows.GENERIC_ALL, uintptr(unsafe.Pointer(&sa)))
	if handle == 0 {
		return 0, err
	}
	if restored, _, err := desktopAPI.NewProc("SetThreadDesktop").Call(old); restored == 0 {
		desktopAPI.NewProc("CloseDesktop").Call(handle)
		return 0, err
	}
	return windows.Handle(handle), nil
}

func startNative(root, executable string, command ProcessCommand, input, output *os.File) (*nativeTree, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return nil, err
	}
	sid, err := windows.StringToSid(fmt.Sprintf("S-1-5-21-%d-%d-%d-%d", binary.LittleEndian.Uint32(random[0:4]),
		binary.LittleEndian.Uint32(random[4:8]), binary.LittleEndian.Uint32(random[8:12]), binary.LittleEndian.Uint32(random[12:16])))
	if err != nil {
		return nil, err
	}
	world, err := windows.StringToSid("S-1-1-0")
	if err != nil {
		return nil, err
	}
	// 公开系统资源与本次登录的窗口站可读，私有目录仍仅授权用户 SID。
	// 不把用户或管理员 SID 加入限制集合；GUI 另限独立桌面与 Job UI 权限。
	groups := []windows.SIDAndAttributes{{Sid: sid}, {Sid: world}}
	var original windows.Token
	if err = windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &original); err != nil {
		return nil, fmt.Errorf("打开当前进程令牌: %w", err)
	}
	defer original.Close()
	tokenGroups, err := original.GetTokenGroups()
	if err != nil {
		return nil, err
	}
	for _, group := range tokenGroups.AllGroups() {
		if group.Attributes&windows.SE_GROUP_LOGON_ID == windows.SE_GROUP_LOGON_ID {
			groups = append(groups, windows.SIDAndAttributes{Sid: group.Sid})
		}
	}
	var token windows.Token
	ok, _, callErr := restrictedToken.Call(uintptr(original), 1, 0, 0, 0, 0, uintptr(len(groups)),
		uintptr(unsafe.Pointer(&groups[0])), uintptr(unsafe.Pointer(&token)))
	if ok == 0 {
		return nil, fmt.Errorf("创建受限令牌: %w", callErr)
	}
	defer token.Close()
	if restricted, err := token.IsRestricted(); err != nil || !restricted {
		return nil, protocol.ErrDenied
	}
	workerSD, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;" + sid.String() + ")")
	if err != nil {
		return nil, fmt.Errorf("设置受限令牌默认 ACL: %w", err)
	}
	acl, _, err := workerSD.DACL()
	if err != nil {
		return nil, err
	}
	for _, path := range []string{root, filepath.Join(root, "bin"), filepath.Join(root, "work"), filepath.Join(root, "proc"), executable} {
		if err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
			return nil, err
		}
	}
	// 受限进程必须能穿过本轮宿主目录到达自己的映像；只授予穿越，
	// 不授予列目录、读其他树或访问宿主材料的权限。
	parent := filepath.Dir(root)
	parentSD, err := windows.GetNamedSecurityInfo(parent, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, err
	}
	parentACL, _, err := parentSD.DACL()
	if err != nil {
		return nil, err
	}
	var pinned runtime.Pinner
	pinned.Pin(sid)
	defer pinned.Unpin()
	entry := windows.EXPLICIT_ACCESS{AccessPermissions: windows.FILE_TRAVERSE, AccessMode: windows.GRANT_ACCESS,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_UNKNOWN, TrusteeValue: windows.TrusteeValueFromSID(sid)}}
	parentACL, err = windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{entry}, parentACL)
	if err != nil {
		return nil, err
	}
	if err = windows.SetNamedSecurityInfo(parent, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, parentACL, nil); err != nil {
		return nil, err
	}
	objectSD, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")(A;;GA;;;" + sid.String() + ")")
	if err != nil {
		return nil, err
	}
	objectACL, _, err := objectSD.DACL()
	if err != nil {
		return nil, err
	}
	defaultACL := struct{ ACL *windows.ACL }{objectACL}
	if err = windows.SetTokenInformation(token, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&defaultACL)), uint32(unsafe.Sizeof(defaultACL))); err != nil {
		return nil, err
	}
	supervisorSD, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return nil, err
	}
	jobSA := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: supervisorSD}
	job, err := windows.CreateJobObject(&jobSA, nil)
	if err != nil {
		return nil, err
	}
	var success bool
	defer func() {
		if !success {
			windows.CloseHandle(job)
		}
	}()
	// 不启用 breakaway 或 KILL_ON_JOB_CLOSE；Job 句柄不交给执行进程。
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, err
	}
	ui := windows.JOBOBJECT_BASIC_UI_RESTRICTIONS{UIRestrictionsClass: 0xff}
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectBasicUIRestrictions, uintptr(unsafe.Pointer(&ui)), uint32(unsafe.Sizeof(ui))); err != nil {
		return nil, err
	}
	desktopName := "sovra-" + filepath.Base(root)
	desktop, err := privateDesktop(desktopName, objectSD)
	if err != nil {
		return nil, fmt.Errorf("创建本轮独立桌面: %w", err)
	}
	defer func() {
		if !success {
			desktopAPI.NewProc("CloseDesktop").Call(uintptr(desktop))
		}
	}()
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, err
	}
	defer attributes.Delete()
	handles := []windows.Handle{windows.Handle(input.Fd()), windows.Handle(output.Fd())}
	for _, handle := range handles {
		if err = windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return nil, err
		}
	}
	if err = attributes.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])); err != nil {
		return nil, err
	}
	startup := windows.StartupInfoEx{StartupInfo: windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{})),
		Flags: windows.STARTF_USESTDHANDLES, StdInput: handles[0], StdOutput: handles[1], StdErr: handles[1]}, ProcThreadAttributeList: attributes.List()}
	startup.Desktop, err = windows.UTF16PtrFromString(desktopName)
	if err != nil {
		return nil, err
	}
	application, err := windows.UTF16PtrFromString(executable)
	if err != nil {
		return nil, err
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{executable}, command.Args...)))
	if err != nil {
		return nil, err
	}
	dir, err := windows.UTF16PtrFromString(filepath.Join(root, "work"))
	if err != nil {
		return nil, err
	}
	environment := utf16.Encode([]rune(strings.Join(append(command.Env, "SOVRA_CONTAINED_DESKTOP="+desktopName), "\x00") + "\x00\x00"))
	processSA := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: objectSD}
	var pi windows.ProcessInformation
	err = windows.CreateProcessAsUser(token, application, line, &processSA, &processSA, true,
		windows.CREATE_SUSPENDED|windows.CREATE_NO_WINDOW|windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT,
		&environment[0], dir, &startup.StartupInfo, &pi)
	if err != nil {
		return nil, fmt.Errorf("暂停创建受限进程: %w", err)
	}
	defer windows.CloseHandle(pi.Thread)
	n := &nativeTree{job: job, process: pi.Process, processID: pi.ProcessId, desktop: desktop}
	// 此时尚未运行用户指令，归组失败只回收本次创建的暂停句柄。
	if err = windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		windows.TerminateProcess(pi.Process, 125)
		windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		windows.CloseHandle(pi.Process)
		return nil, err
	}
	var exited, kernel, userTime windows.Filetime
	if err = windows.GetProcessTimes(pi.Process, &n.creation, &exited, &kernel, &userTime); err != nil {
		windows.TerminateJobObject(job, 125)
		windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		windows.CloseHandle(pi.Process)
		return nil, err
	}
	for _, child := range command.Descendants {
		process, err := startJobChild(token, n.process, executable, desktopName, child, handles, objectSD)
		if err != nil {
			windows.TerminateJobObject(job, 125)
			windows.WaitForSingleObject(pi.Process, windows.INFINITE)
			windows.CloseHandle(pi.Process)
			return nil, fmt.Errorf("宿主创建原父进程的独占后代: %w", err)
		}
		n.children = append(n.children, process)
	}
	if _, err = windows.ResumeThread(pi.Thread); err != nil {
		windows.TerminateJobObject(job, 125)
		windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		windows.CloseHandle(pi.Process)
		return nil, err
	}
	success = true
	return n, nil
}

func processChild([]string) (bool, error)   { return false, nil }
func (n *nativeTree) childExitCodes() []int { return append([]int(nil), n.childCodes...) }

// 受限进程没有自行扩展权限的入口；宿主只为已登记原任务创建同一令牌、
// 桌面和 Job 下的后代。PARENT_PROCESS 由原生句柄建立真实父子归属。
func startJobChild(token windows.Token, parent windows.Handle, executable, desktop string, command ProcessCommand, handles []windows.Handle, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	attributes, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return 0, err
	}
	defer attributes.Delete()
	if err = attributes.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])); err != nil {
		return 0, err
	}
	if err = attributes.Update(windows.PROC_THREAD_ATTRIBUTE_PARENT_PROCESS, unsafe.Pointer(&parent), unsafe.Sizeof(parent)); err != nil {
		return 0, err
	}
	startup := windows.StartupInfoEx{StartupInfo: windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{})), Flags: windows.STARTF_USESTDHANDLES,
		StdInput: handles[0], StdOutput: handles[1], StdErr: handles[1]}, ProcThreadAttributeList: attributes.List()}
	startup.Desktop, err = windows.UTF16PtrFromString(desktop)
	if err != nil {
		return 0, err
	}
	application, err := windows.UTF16PtrFromString(executable)
	if err != nil {
		return 0, err
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{executable}, command.Args...)))
	if err != nil {
		return 0, err
	}
	environment := utf16.Encode([]rune(strings.Join(append(command.Env, "SOVRA_CONTAINED_DESKTOP="+desktop), "\x00") + "\x00\x00"))
	security := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	var pi windows.ProcessInformation
	if err = windows.CreateProcessAsUser(token, application, line, &security, &security, true,
		windows.CREATE_SUSPENDED|windows.CREATE_NO_WINDOW|windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT, &environment[0], nil, &startup.StartupInfo, &pi); err != nil {
		return 0, err
	}
	defer windows.CloseHandle(pi.Thread)
	parentID, err := windows.GetProcessId(parent)
	var info windows.PROCESS_BASIC_INFORMATION
	if err == nil {
		err = windows.NtQueryInformationProcess(pi.Process, windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil)
	}
	if err == nil && info.InheritedFromUniqueProcessId != uintptr(parentID) {
		err = protocol.ErrDenied
	}
	if err == nil {
		_, err = windows.ResumeThread(pi.Thread)
	}
	if err != nil {
		// 尚未执行用户指令，仅读取并回收本次暂停创建的原句柄。
		windows.TerminateProcess(pi.Process, 125)
		windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		windows.CloseHandle(pi.Process)
		return 0, err
	}
	return pi.Process, nil
}
func (n *nativeTree) pid() int { return int(n.processID) }
func (n *nativeTree) verify() error {
	_, err := n.members()
	return err
}

func (n *nativeTree) members() (int, error) {
	if n.closed {
		return -1, protocol.ErrUnknown
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(n.process, &created, &exited, &kernel, &user); err != nil {
		return -1, err
	}
	if created != n.creation {
		return -1, protocol.ErrDenied
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(n.job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)), nil); err != nil {
		return -1, err
	}
	if limits.BasicLimitInformation.LimitFlags&(windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK|windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK|windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE) != 0 {
		return -1, protocol.ErrDenied
	}
	// 超过已知观察上界则拒绝；绝不以截断的父 PID 列表报告完整。
	var list struct {
		Assigned, Count uint32
		IDs             [4096]uintptr
	}
	if err := windows.QueryInformationJobObject(n.job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil {
		return -1, err
	}
	if list.Assigned != list.Count || list.Count > uint32(len(list.IDs)) {
		return -1, protocol.ErrUnknown
	}
	return int(list.Count), nil
}

func (n *nativeTree) kill() error { return windows.TerminateJobObject(n.job, 124) }
func (n *nativeTree) wait(parent func(int, string)) (int, error) {
	status, err := windows.WaitForSingleObject(n.process, windows.INFINITE)
	if err != nil || status != windows.WAIT_OBJECT_0 {
		return -1, protocol.ErrUnknown
	}
	var code uint32
	if err = windows.GetExitCodeProcess(n.process, &code); err != nil {
		return -1, err
	}
	if parent != nil {
		parent(int(code), fmt.Sprintf("wait=%d exit=%d", status, code))
	}
	for _, child := range n.children {
		status, err := windows.WaitForSingleObject(child, windows.INFINITE)
		if err != nil || status != windows.WAIT_OBJECT_0 {
			return -1, protocol.ErrUnknown
		}
		var childCode uint32
		if err = windows.GetExitCodeProcess(child, &childCode); err != nil {
			return -1, err
		}
		n.childCodes = append(n.childCodes, int(childCode))
	}
	return int(code), nil
}

func (n *nativeTree) waitDetail() string { return fmt.Sprintf("child_exit=%v", n.childCodes) }

func (n *nativeTree) close() error {
	n.closed = true
	err := windows.CloseHandle(n.process)
	for _, child := range n.children {
		if other := windows.CloseHandle(child); err == nil {
			err = other
		}
	}
	if other := windows.CloseHandle(n.job); err == nil {
		err = other
	}
	if closed, _, other := desktopAPI.NewProc("CloseDesktop").Call(uintptr(n.desktop)); closed == 0 && err == nil {
		err = other
	}
	return err
}
