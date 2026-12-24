package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"debug/pe"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"sovra/internal/store"
)

const (
	winPackagePolicy  = 0x2000f
	winSecurityCaps   = 0x20009
	winChildPolicy    = 0x2000e
	winFileWrite      = 0x12019f
	winDirectoryWrite = winFileWrite | 0x20 | 0x40
	winMitigations    = uint64(0x10000000 | 0x100000000 | 0x1000000000 | 0x10000000000000 | 0x100000000000000)
)

var winKernel = windows.NewLazySystemDLL("kernel32.dll")
var winObjects = windows.NewLazySystemDLL("kernelbase.dll")
var winUserenv = windows.NewLazySystemDLL("userenv.dll")
var windowsStationMu sync.Mutex

// 系统按固定公开能力名派生 SID；不读取用户配置或授予网络能力。
var windowsRegistryCapability = sync.OnceValues(func() (*windows.SID, error) {
	name, _ := windows.UTF16PtrFromString("registryRead")
	var groups, capabilities **windows.SID
	var groupCount, capabilityCount uint32
	proc := winObjects.NewProc("DeriveCapabilitySidsFromName")
	if err := proc.Find(); err != nil {
		return nil, err
	}
	ok, _, err := proc.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&groups)), uintptr(unsafe.Pointer(&groupCount)), uintptr(unsafe.Pointer(&capabilities)), uintptr(unsafe.Pointer(&capabilityCount)))
	if ok == 0 {
		return nil, err
	}
	defer func() {
		for _, item := range []struct {
			values **windows.SID
			count  uint32
		}{{groups, groupCount}, {capabilities, capabilityCount}} {
			if item.values != nil && item.count <= 16 {
				for _, sid := range unsafe.Slice(item.values, int(item.count)) {
					_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(sid)))
				}
				_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(item.values)))
			}
		}
	}()
	if capabilityCount != 1 || capabilities == nil || groupCount > 16 {
		return nil, ErrSessionDisabled
	}
	sid := unsafe.Slice(capabilities, 1)[0]
	if sid == nil || !sid.IsValid() {
		return nil, ErrSessionDisabled
	}
	return windows.StringToSid(sid.String())
})

// 只创建本次独占桌面，恢复创建线程；不修改现有桌面或窗口站。
func windowsPrivateDesktop(name, user, sid string) (station, desktop windows.Handle, err error) {
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;GA;;;%s)(A;;GA;;;%s)", user, sid))
	if err != nil {
		return 0, 0, err
	}
	desktop, err = privateDesktop(name, sd)
	if err != nil {
		return 0, 0, launchFailure("windows_desktop_create", err, nil)
	}
	label, err := windows.SecurityDescriptorFromString("S:(ML;;NW;;;LW)")
	if err != nil {
		return 0, desktop, err
	}
	sacl, _, err := label.SACL()
	if err != nil {
		return 0, desktop, err
	}
	err = windows.SetSecurityInfo(desktop, windows.SE_WINDOW_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, sacl)
	if err != nil {
		return 0, desktop, launchFailure("windows_desktop_integrity", err, nil)
	}
	return 0, desktop, nil
}

func windowsPackageEnvironment(in []string, dir, profile string) []string {
	base := filepath.Join(dir, "appdata", "Packages", strings.ToLower(profile), "AC")
	result := append([]string(nil), in...)
	for i, value := range result {
		key, _, _ := strings.Cut(value, "=")
		switch key {
		case "LOCALAPPDATA":
			result[i] = key + "=" + base
		case "TEMP", "TMP":
			result[i] = key + "=" + filepath.Join(base, "Temp")
		}
	}
	return result
}

type windowsPinned struct {
	path, digest string
	info         os.FileInfo
}

func windowsPin(path, digest string) (windowsPinned, error) {
	info, err := launchImage(path, digest, nil)
	if err != nil {
		return windowsPinned{}, err
	}
	f, err := pe.Open(path)
	if err != nil {
		return windowsPinned{}, ErrSessionDisabled
	}
	defer f.Close()
	if f.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
		return windowsPinned{}, ErrSessionDisabled
	}
	return windowsPinned{path, digest, info}, nil
}

func windowsStrings(items []string) bool {
	total := 0
	if len(items) > 128 {
		return false
	}
	for _, value := range items {
		total += len(value) + 1
		if strings.ContainsRune(value, 0) || total > MaxSessionFrameBytes {
			return false
		}
	}
	return true
}

// NewWindowsLauncher 只接受受信宿主的固定对象；系统限制先于目标执行。
func NewWindowsLauncher(c WindowsLaunchConfig) (ProcessLauncher, error) {
	if runtime.GOARCH != "amd64" || c.Root.check() != nil || !windowsStrings(c.RolePrefix) || !windowsStrings(c.BridgeArguments) || launchDigest(c.BridgeArguments) != c.Spec.BridgeArgumentsDigest || len(c.RuntimeFiles) > 32 || c.Spec.Purpose != LaunchNoAccount && c.VerifyEgress == nil {
		return nil, ErrSessionDisabled
	}
	c.RolePrefix = append([]string(nil), c.RolePrefix...)
	c.BridgeArguments = append([]string(nil), c.BridgeArguments...)
	c.RuntimeFiles = append([]WindowsRuntimeFile(nil), c.RuntimeFiles...)
	image, err := windowsPin(c.Spec.ImagePath, c.Spec.ImageDigest)
	if err != nil {
		return nil, launchFailure("windows_image_registration", err, nil)
	}
	bridge, err := windowsPin(c.Spec.BridgeImagePath, c.Spec.BridgeImageDigest)
	if err != nil {
		return nil, launchFailure("windows_bridge_registration", err, nil)
	}
	libraries := make([]windowsPinned, len(c.RuntimeFiles))
	seen := map[string]bool{"role.exe": true, "bridge.exe": true}
	for i, file := range c.RuntimeFiles {
		name := strings.ToLower(file.Name)
		if filepath.Base(file.Name) != file.Name || !strings.HasSuffix(name, ".dll") || seen[name] {
			return nil, ErrSessionDisabled
		}
		seen[name] = true
		libraries[i], err = windowsPin(file.Source, file.Digest)
		if err != nil {
			return nil, launchFailure("windows_runtime_registration", err, nil)
		}
	}
	var active sync.Map
	create := func(ctx context.Context, in SessionLaunch) (SessionProcess, error) {
		if ctx.Err() != nil {
			return SessionProcess{}, ctx.Err()
		}
		if launchDigest(in.Environment) != launchDigest(sessionEnvironment(in.Directory)) {
			return SessionProcess{}, launchFailure("windows_environment", ErrSessionDisabled, nil)
		}
		if c.Root.check() != nil || filepath.Dir(in.Directory) != c.Root.path || !strings.HasPrefix(filepath.Base(in.Directory), "role-") || sessionPrivateDir(in.Directory) != nil || !windowsStrings(in.Arguments) {
			return SessionProcess{}, ErrSessionDirectory
		}
		pair := &windowsPair{config: c, launch: cloneLaunch(in)}
		if err := pair.prepare(image, bridge, libraries); err != nil {
			return pair.process(), launchFailure("windows_preparation", err, nil)
		}
		var creationErr error
		pair.role, creationErr = pair.startEndpoint("role.exe", append(append([]string(nil), c.RolePrefix...), in.Arguments...))
		if creationErr != nil {
			return pair.process(), launchFailure("windows_role_creation", creationErr, nil)
		}
		pair.bridge, creationErr = pair.startEndpoint("bridge.exe", c.BridgeArguments)
		if creationErr != nil {
			return pair.process(), launchFailure("windows_bridge_creation", creationErr, nil)
		}
		p := pair.process()
		active.Store(p.PID, pair)
		pair.release = func() { active.CompareAndDelete(p.PID, pair) }
		if _, creationErr = windows.ResumeThread(pair.role.thread); creationErr != nil {
			return p, launchFailure("windows_role_resume", creationErr, nil)
		}
		if _, creationErr = windows.ResumeThread(pair.bridge.thread); creationErr != nil {
			return p, launchFailure("windows_bridge_resume", creationErr, nil)
		}
		go func() {
			select {
			case <-ctx.Done():
			case <-pair.role.done:
			}
			_ = pair.stop()
		}()
		go func() { _, _ = io.Copy(io.Discard, pair.bridge.errors) }()
		return p, nil
	}
	verify := func(ctx context.Context, in SessionLaunch, p SessionProcess) (ProcessEvidence, error) {
		item, ok := active.Load(p.PID)
		if !ok || ctx.Err() != nil {
			return ProcessEvidence{}, ErrSessionUnknown
		}
		return item.(*windowsPair).verify(ctx, in, p)
	}
	return NewTrustedLauncher(c.Spec, create, verify)
}

type windowsDirectoryLease struct {
	identity string
	acl      []byte
	owner    string
}

// 仅登记本次受信创建的原目录；任意包 SID 或更换后的目录均不能复用。
var windowsDirectories = struct {
	sync.Mutex
	items map[string]windowsDirectoryLease
}{items: map[string]windowsDirectoryLease{}}

func windowsACLBytes(acl *windows.ACL) []byte {
	if acl == nil {
		return nil
	}
	size := *(*uint16)(unsafe.Add(unsafe.Pointer(acl), 2))
	if size < uint16(unsafe.Sizeof(*acl)) || size > 4096 {
		return nil
	}
	return append([]byte(nil), unsafe.Slice((*byte)(unsafe.Pointer(acl)), int(size))...)
}

func windowsLeasedACL(path string, acl *windows.ACL) (bool, bool) {
	windowsDirectories.Lock()
	defer windowsDirectories.Unlock()
	lease, ok := windowsDirectories.items[path]
	if !ok {
		return false, false
	}
	id, err := directoryID(path)
	return true, err == nil && id == lease.identity && bytes.Equal(windowsACLBytes(acl), lease.acl)
}

func windowsSetSecurity(path, sddl string, label bool) (*windows.ACL, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	flags := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	var sacl *windows.ACL
	if label {
		sacl, _, err = sd.SACL()
		if err != nil {
			return nil, err
		}
		flags |= windows.LABEL_SECURITY_INFORMATION
	}
	if err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, flags, nil, nil, acl, sacl); err != nil {
		return nil, err
	}
	return acl, nil
}

type windowsPair struct {
	mu                 sync.Mutex
	config             WindowsLaunchConfig
	launch             SessionLaunch
	profile, sid, user string
	bin                string
	binIdentity        string
	paths              map[string]string
	leases             map[string]bool
	directories        []windows.Handle
	files              []*os.File
	role, bridge       *windowsEndpoint
	release            func()
	once               sync.Once
	cleaned            bool
	station, desktop   windows.Handle
	desktopName        string
}

func (p *windowsPair) prepare(image, bridge windowsPinned, libraries []windowsPinned) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	p.user = user.User.Sid.String()
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return err
	}
	p.profile = "Sovra.B19." + hex.EncodeToString(random[:])
	name, _ := windows.UTF16PtrFromString(p.profile)
	description, _ := windows.UTF16PtrFromString("Sovra private role runtime")
	var sid *windows.SID
	hr, _, _ := winUserenv.NewProc("CreateAppContainerProfile").Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(description)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if int32(hr) < 0 {
		p.profile = ""
		return syscall.Errno(uint32(hr))
	}
	if sid == nil || !sid.IsValid() {
		return ErrSessionUnknown
	}
	defer windows.FreeSid(sid)
	p.sid = sid.String()
	p.paths = map[string]string{}
	sddl := fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;RC;;;OW)(A;OIIO;0x%x;;;%s)(A;CI;0x%x;;;%s)S:(ML;OICI;NW;;;LW)", p.user, winFileWrite, p.sid, winDirectoryWrite, p.sid)
	paths := []string{filepath.Join(p.launch.Directory, "home"), filepath.Join(p.launch.Directory, "tmp"), filepath.Join(p.launch.Directory, "config"), filepath.Join(p.launch.Directory, "appdata"), p.launch.Directory}
	for _, path := range paths {
		if sessionPrivateDir(path) != nil {
			return ErrSessionDirectory
		}
		id, err := directoryID(path)
		if err != nil {
			return err
		}
		wide, _ := windows.UTF16PtrFromString(path)
		h, err := windows.CreateFile(wide, windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return err
		}
		p.directories = append(p.directories, h)
		p.paths[path] = id
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	windowsDirectories.Lock()
	for _, path := range paths {
		if _, exists := windowsDirectories.items[path]; exists {
			windowsDirectories.Unlock()
			return ErrSessionBusy
		}
	}
	for _, path := range paths {
		windowsDirectories.items[path] = windowsDirectoryLease{p.paths[path], windowsACLBytes(acl), p.profile}
	}
	p.leases = make(map[string]bool, len(paths))
	for _, path := range paths {
		p.leases[path] = true
	}
	windowsDirectories.Unlock()
	for _, path := range paths {
		if _, err := windowsSetSecurity(path, sddl, true); err != nil {
			return err
		}
		if sessionPrivateDir(path) != nil {
			return ErrSessionDirectory
		}
	}
	if err = os.MkdirAll(filepath.Join(p.launch.Directory, "appdata", "Packages", strings.ToLower(p.profile), "AC", "Temp"), 0700); err != nil {
		return err
	}
	p.bin, err = os.MkdirTemp(p.launch.Directory, "native-")
	if err != nil {
		return err
	}
	p.binIdentity, err = directoryID(p.bin)
	if err != nil {
		return err
	}
	readOnly := fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;RC;;;OW)(A;OICI;GRGX;;;%s)S:(ML;OICI;NW;;;ME)", p.user, p.sid)
	if _, err = windowsSetSecurity(p.bin, readOnly, true); err != nil {
		return err
	}
	inputs := append([]windowsPinned{image, bridge}, libraries...)
	names := []string{"role.exe", "bridge.exe"}
	for _, file := range p.config.RuntimeFiles {
		names = append(names, file.Name)
	}
	for i, pin := range inputs {
		if _, err = launchImage(pin.path, pin.digest, pin.info); err != nil {
			return err
		}
		source, err := os.Open(pin.path)
		if err != nil {
			return err
		}
		target := filepath.Join(p.bin, names[i])
		output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			_ = source.Close()
			return err
		}
		_, copyErr := io.Copy(output, io.LimitReader(source, 256<<20+1))
		closeErr := output.Close()
		_ = source.Close()
		if err = errors.Join(copyErr, closeErr); err != nil {
			return err
		}
		if _, err = launchImage(target, pin.digest, nil); err != nil {
			return err
		}
		if _, err = windowsSetSecurity(target, readOnly, true); err != nil {
			return err
		}
		wide, _ := windows.UTF16PtrFromString(target)
		h, err := windows.CreateFile(wide, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return err
		}
		p.files = append(p.files, os.NewFile(uintptr(h), target))
	}
	p.desktopName = "sovra-" + strings.TrimPrefix(p.profile, "Sovra.B19.")
	p.station, p.desktop, err = windowsPrivateDesktop(p.desktopName, p.user, p.sid)
	if err != nil {
		return launchFailure("windows_private_desktop", err, nil)
	}
	return nil
}

type windowsEndpoint struct {
	mu                        sync.Mutex
	process, thread, job      windows.Handle
	pid                       uint32
	created                   windows.Filetime
	image, command, directory string
	environment               []string
	physicalEnvironment       []string
	user, desktopName         string
	defaultACL                []byte
	input, output, errors     *os.File
	standard                  [3]windows.Handle
	pipeNames                 [3]string
	pipeProof                 [3]windows.Handle
	handle                    string
	done                      chan struct{}
	exit                      EndpointExit
	waitErr                   error
	assigned                  bool
}

type windowsSecurityCapabilities struct {
	SID             *windows.SID
	Capabilities    *windows.SIDAndAttributes
	Count, Reserved uint32
}

func (p *windowsPair) startEndpoint(name string, args []string) (*windowsEndpoint, error) {
	if err := windowsVerifyDesktop(p.desktop, p.desktopName, p.user, p.sid); err != nil {
		return nil, launchFailure("windows_private_desktop", err, nil)
	}
	ep := &windowsEndpoint{image: filepath.Join(p.bin, name), directory: p.launch.Directory, user: p.user, desktopName: p.desktopName, environment: append([]string(nil), p.launch.Environment...), physicalEnvironment: windowsPackageEnvironment(p.launch.Environment, p.launch.Directory, p.profile), done: make(chan struct{})}
	inputRead, inputWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outputRead, outputWrite, err := os.Pipe()
	if err != nil {
		_ = inputRead.Close()
		_ = inputWrite.Close()
		return nil, err
	}
	errorRead, errorWrite, err := os.Pipe()
	if err != nil {
		_ = inputRead.Close()
		_ = inputWrite.Close()
		_ = outputRead.Close()
		_ = outputWrite.Close()
		return nil, err
	}
	ep.input, ep.output, ep.errors = inputWrite, outputRead, errorRead
	defer inputRead.Close()
	defer outputWrite.Close()
	defer errorWrite.Close()
	started := false
	defer func() {
		if !started {
			_ = ep.input.Close()
			_ = ep.output.Close()
			_ = ep.errors.Close()
			for _, proof := range ep.pipeProof {
				if proof != 0 {
					_ = windows.CloseHandle(proof)
				}
			}
			if ep.job != 0 {
				_ = windows.CloseHandle(ep.job)
			}
		}
	}()
	ep.job, err = windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	limits.BasicLimitInformation.ActiveProcessLimit = 1
	if _, err = windows.SetInformationJobObject(ep.job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, err
	}
	ui := windows.JOBOBJECT_BASIC_UI_RESTRICTIONS{UIRestrictionsClass: 0xff}
	if _, err = windows.SetInformationJobObject(ep.job, windows.JobObjectBasicUIRestrictions, uintptr(unsafe.Pointer(&ui)), uint32(unsafe.Sizeof(ui))); err != nil {
		return nil, err
	}
	attrs, err := windows.NewProcThreadAttributeList(5)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	sid, err := windows.StringToSid(p.sid)
	if err != nil {
		return nil, err
	}
	caps := windowsSecurityCapabilities{SID: sid}
	registry, err := windowsRegistryCapability()
	if err != nil {
		return nil, err
	}
	capability := windows.SIDAndAttributes{Sid: registry, Attributes: windows.SE_GROUP_ENABLED}
	caps.Capabilities, caps.Count = &capability, 1
	policy, child := uint32(1), uint32(1)
	mitigation := winMitigations
	for i, file := range []*os.File{inputRead, outputWrite, errorWrite} {
		if err = windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(file.Fd()), windows.CurrentProcess(), &ep.standard[i], 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return nil, err
		}
		defer windows.CloseHandle(ep.standard[i])
		if err = windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(file.Fd()), windows.CurrentProcess(), &ep.pipeProof[i], 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return nil, err
		}
	}
	for _, item := range []struct {
		kind  uintptr
		value unsafe.Pointer
		size  uintptr
	}{
		{windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&ep.standard[0]), unsafe.Sizeof(ep.standard)},
		{winSecurityCaps, unsafe.Pointer(&caps), unsafe.Sizeof(caps)},
		{winPackagePolicy, unsafe.Pointer(&policy), unsafe.Sizeof(policy)},
		{winChildPolicy, unsafe.Pointer(&child), unsafe.Sizeof(child)},
		{windows.PROC_THREAD_ATTRIBUTE_MITIGATION_POLICY, unsafe.Pointer(&mitigation), unsafe.Sizeof(mitigation)},
	} {
		if err = attrs.Update(item.kind, item.value, item.size); err != nil {
			return nil, launchFailure("windows_creation_attributes", err, nil)
		}
	}
	ep.command = windows.ComposeCommandLine(append([]string{ep.image}, args...))
	application, _ := windows.UTF16PtrFromString(ep.image)
	command, _ := windows.UTF16PtrFromString(ep.command)
	directory, _ := windows.UTF16PtrFromString(ep.directory)
	env := append([]string(nil), ep.environment...)
	sort.Slice(env, func(i, j int) bool { return strings.ToUpper(env[i]) < strings.ToUpper(env[j]) })
	block := utf16.Encode([]rune(strings.Join(env, "\x00") + "\x00\x00"))
	startup := windows.StartupInfoEx{StartupInfo: windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{})), Flags: windows.STARTF_USESTDHANDLES, StdInput: ep.standard[0], StdOutput: ep.standard[1], StdErr: ep.standard[2]}, ProcThreadAttributeList: attrs.List()}
	startup.Desktop, _ = windows.UTF16PtrFromString(p.desktopName)
	var pi windows.ProcessInformation
	// 不创建或继承控制台；角色只持有三条固定管道。
	err = windows.CreateProcess(application, command, nil, nil, true, windows.CREATE_SUSPENDED|windows.DETACHED_PROCESS|windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT, &block[0], directory, &startup.StartupInfo, &pi)
	if err != nil {
		return nil, launchFailure("windows_create_process", err, nil)
	}
	started = true
	ep.process, ep.thread, ep.pid = pi.Process, pi.Thread, pi.ProcessId
	go ep.wait()
	if err = windows.AssignProcessToJobObject(ep.job, ep.process); err != nil {
		_ = windows.TerminateProcess(ep.process, 125)
		return ep, launchFailure("windows_job_assignment", err, nil)
	}
	ep.assigned = true
	var exit, kernel, user windows.Filetime
	if err = windows.GetProcessTimes(ep.process, &ep.created, &exit, &kernel, &user); err != nil {
		return ep, launchFailure("windows_creation_identity", err, nil)
	}
	ep.handle = fmt.Sprintf("win:%d:%d:%d", ep.pid, ep.created.HighDateTime, ep.created.LowDateTime)
	for i, proof := range ep.pipeProof {
		ep.pipeNames[i] = fmt.Sprintf("%s:%d", ep.handle, proof)
	}
	var token windows.Token
	if err = windows.OpenProcessToken(ep.process, windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT, &token); err != nil {
		return ep, err
	}
	defer token.Close()
	defaultSD, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;FA;;;%s)(A;;RC;;;OW)(A;;0x%x;;;%s)", p.user, winFileWrite, p.sid))
	if err != nil {
		return ep, err
	}
	acl, _, err := defaultSD.DACL()
	if err != nil {
		return ep, err
	}
	defaultDACL := struct{ ACL *windows.ACL }{acl}
	ep.defaultACL = windowsACLBytes(acl)
	if err = windows.SetTokenInformation(token, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&defaultDACL)), uint32(unsafe.Sizeof(defaultDACL))); err != nil {
		return ep, launchFailure("windows_default_dacl", err, nil)
	}
	if err = ep.verify(p.sid); err != nil {
		return ep, err
	}
	return ep, nil
}

func (ep *windowsEndpoint) wait() {
	status, err := windows.WaitForSingleObject(ep.process, windows.INFINITE)
	var code uint32
	if err == nil && status == windows.WAIT_OBJECT_0 {
		err = windows.GetExitCodeProcess(ep.process, &code)
	} else if err == nil {
		err = ErrSessionUnknown
	}
	ep.mu.Lock()
	ep.exit = EndpointExit{Code: int(code), Confirmed: err == nil}
	ep.waitErr = err
	ep.mu.Unlock()
	close(ep.done)
}
func (ep *windowsEndpoint) result() EndpointExit {
	if ep == nil {
		return EndpointExit{Code: 0, Confirmed: true}
	}
	ep.mu.Lock()
	defer ep.mu.Unlock()
	return ep.exit
}
func (ep *windowsEndpoint) stop() error {
	if ep == nil || ep.result().Confirmed {
		return nil
	}
	if !ep.assigned {
		return windows.TerminateProcess(ep.process, 125)
	}
	return windows.TerminateJobObject(ep.job, 125)
}
func (p *windowsPair) stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return errors.Join(p.role.stop(), p.bridge.stop())
}
func (p *windowsPair) exits() (EndpointExit, EndpointExit) { return p.role.result(), p.bridge.result() }
func (p *windowsPair) wait() (int, error) {
	p.once.Do(func() {
		if p.role != nil {
			<-p.role.done
		}
		_ = p.stop()
		if p.bridge != nil {
			<-p.bridge.done
		}
	})
	exit, err := p.finish(context.Background())
	if err != nil {
		// 共用监督器只在非负总码时释放占用；原码由 ExitEvidence 独立保留。
		return -1, err
	}
	return exit.Code, nil
}
func (p *windowsPair) process() SessionProcess {
	s := SessionProcess{Identity: p.launch.Identity, Wait: p.wait, Stop: p.stop, ExitEvidence: p.exits}
	if p.role != nil {
		s.PID = int(p.role.pid)
		s.Input = p.role.input
		s.Output = p.role.output
		s.Errors = p.role.errors
	}
	if p.bridge != nil {
		s.BridgePID = int(p.bridge.pid)
		s.BridgeInput = p.bridge.output
		s.BridgeOutput = p.bridge.input
	}
	s.LookupExit = p.finish
	return s
}

// 只核对原句柄，不重启进程或重复输入。清理失败后的再次核对接续剩余资源。
func (p *windowsPair) finish(ctx context.Context) (ProcessExit, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return ProcessExit{}, err
	}
	if !p.cleaned {
		for _, ep := range []*windowsEndpoint{p.role, p.bridge} {
			if ep == nil {
				continue
			}
			select {
			case <-ep.done:
			default:
				return ProcessExit{}, ErrSessionUnknown
			}
			if !ep.result().Confirmed {
				status, err := windows.WaitForSingleObject(ep.process, 0)
				if err != nil || status != windows.WAIT_OBJECT_0 {
					return ProcessExit{}, ErrSessionUnknown
				}
				var code uint32
				if err = windows.GetExitCodeProcess(ep.process, &code); err != nil {
					return ProcessExit{}, err
				}
				ep.mu.Lock()
				ep.exit, ep.waitErr = EndpointExit{Code: int(code), Confirmed: true}, nil
				ep.mu.Unlock()
			}
		}
		if err := p.cleanup(); err != nil {
			return ProcessExit{}, err
		}
		p.cleaned = true
		if p.release != nil {
			p.release()
		}
	}
	a, b := p.exits()
	return ProcessExit{Code: a.Code, Confirmed: true, Role: a, Bridge: b}, nil
}

// 调用者持有 p.mu，两个端点已退出。每个成功关闭/撤销的资源立即移出待清理集合。
func (p *windowsPair) cleanup() error {
	for _, ep := range []*windowsEndpoint{p.role, p.bridge} {
		if ep == nil {
			continue
		}
		if !ep.result().Confirmed {
			return ErrSessionUnknown
		}
		var count struct {
			Assigned, Count uint32
			IDs             [2]uintptr
		}
		if ep.job != 0 {
			if err := windows.QueryInformationJobObject(ep.job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&count)), uint32(unsafe.Sizeof(count)), nil); err != nil || count.Assigned != 0 || count.Count != 0 {
				return ErrSessionUnknown
			}
		}
	}
	for i, file := range p.files {
		if file != nil {
			if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
				return err
			}
			p.files[i] = nil
		}
	}
	for i, h := range p.directories {
		if h != 0 {
			if err := windows.CloseHandle(h); err != nil {
				return err
			}
			p.directories[i] = 0
		}
	}
	if p.bin != "" {
		resolved, err := filepath.EvalSymlinks(p.bin)
		id, idErr := directoryID(p.bin)
		if err != nil || idErr != nil || resolved != p.bin || id != p.binIdentity || p.config.Root.check() != nil || filepath.Dir(p.bin) != p.launch.Directory || !strings.HasPrefix(filepath.Base(p.bin), "native-") {
			return ErrSessionDirectory
		}
		if err := os.RemoveAll(p.bin); err != nil {
			return err
		}
		p.bin = ""
	}
	private := fmt.Sprintf("D:P(A;OICI;FA;;;%s)", p.user)
	if len(p.leases) != 0 {
		for path := range p.leases {
			id := p.paths[path]
			current, err := directoryID(path)
			if err != nil || current != id {
				return ErrSessionDirectory
			}
			windowsDirectories.Lock()
			if lease, ok := windowsDirectories.items[path]; !ok || lease.owner != p.profile || lease.identity != id {
				windowsDirectories.Unlock()
				return ErrSessionUnknown
			}
			windowsDirectories.Unlock()
			if _, err = windowsSetSecurity(path, private, false); err != nil {
				return err
			}
			windowsDirectories.Lock()
			delete(windowsDirectories.items, path)
			windowsDirectories.Unlock()
			delete(p.leases, path)
		}
	}
	if p.profile != "" {
		name, _ := windows.UTF16PtrFromString(p.profile)
		hr, _, _ := winUserenv.NewProc("DeleteAppContainerProfile").Call(uintptr(unsafe.Pointer(name)))
		if int32(hr) < 0 {
			return syscall.Errno(uint32(hr))
		}
		p.profile = ""
	}
	for _, ep := range []*windowsEndpoint{p.role, p.bridge} {
		if ep != nil {
			for i, proof := range ep.pipeProof {
				if proof != 0 {
					if err := windows.CloseHandle(proof); err != nil {
						return err
					}
					ep.pipeProof[i] = 0
				}
			}
			for _, handle := range []*windows.Handle{&ep.thread, &ep.process, &ep.job} {
				if *handle != 0 {
					if err := windows.CloseHandle(*handle); err != nil {
						return err
					}
					*handle = 0
				}
			}
			for _, file := range []*os.File{ep.input, ep.output, ep.errors} {
				if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
					return err
				}
			}
		}
	}
	if p.desktop != 0 {
		closed, _, err := desktopAPI.NewProc("CloseDesktop").Call(uintptr(p.desktop))
		if closed == 0 {
			return err
		}
		p.desktop = 0
	}
	if p.station != 0 {
		closed, _, err := desktopAPI.NewProc("CloseWindowStation").Call(uintptr(p.station))
		if closed == 0 {
			return err
		}
		p.station = 0
	}
	return nil
}

func windowsSpan(buffer []byte, address uintptr, size uintptr) unsafe.Pointer {
	if len(buffer) == 0 {
		return nil
	}
	start := uintptr(unsafe.Pointer(&buffer[0]))
	if address < start || address-start > uintptr(len(buffer)) || size > uintptr(len(buffer))-(address-start) {
		return nil
	}
	return unsafe.Add(unsafe.Pointer(&buffer[0]), address-start)
}

type windowsUnicode struct {
	Length, MaximumLength uint16
	Buffer                uintptr
}

func windowsUnicodeText(buffer []byte, u windowsUnicode) (string, error) {
	if u.Length%2 != 0 || u.Length > u.MaximumLength || u.Length > MaxSessionFrameBytes-2 {
		return "", ErrSessionUnknown
	}
	if u.Length == 0 {
		return "", nil
	}
	ptr := windowsSpan(buffer, u.Buffer, uintptr(u.Length))
	if ptr == nil {
		return "", ErrSessionUnknown
	}
	return string(utf16.Decode(unsafe.Slice((*uint16)(ptr), int(u.Length)/2))), nil
}
func windowsSamePipe(handle, proof windows.Handle) bool {
	kind, err := windows.GetFileType(handle)
	if err != nil || kind != windows.FILE_TYPE_PIPE {
		return false
	}
	proc := winObjects.NewProc("CompareObjectHandles")
	if proc.Find() != nil {
		return false
	}
	same, _, _ := proc.Call(uintptr(handle), uintptr(proof))
	return same != 0
}

func windowsTokenInfo(token windows.Token, class uint32) ([]byte, error) {
	buffer := make([]byte, 32768)
	var got uint32
	if err := windows.GetTokenInformation(token, class, &buffer[0], uint32(len(buffer)), &got); err != nil {
		return nil, err
	}
	if got == 0 || got > uint32(len(buffer)) {
		return nil, ErrSessionUnknown
	}
	return buffer[:got], nil
}
func windowsTokenDWORD(token windows.Token, class uint32, expected uint32) error {
	var value, got uint32
	if err := windows.GetTokenInformation(token, class, (*byte)(unsafe.Pointer(&value)), uint32(unsafe.Sizeof(value)), &got); err != nil {
		return err
	}
	if got != 4 || value != expected {
		return store.ErrRoleSession
	}
	return nil
}
func windowsBufferSID(buffer []byte, address uintptr) (*windows.SID, error) {
	ptr := windowsSpan(buffer, address, 8)
	if ptr == nil {
		return nil, ErrSessionUnknown
	}
	count := *(*uint8)(unsafe.Add(ptr, 1))
	if count > 15 || windowsSpan(buffer, address, uintptr(8+4*int(count))) == nil {
		return nil, ErrSessionUnknown
	}
	sid := (*windows.SID)(ptr)
	if !sid.IsValid() {
		return nil, ErrSessionUnknown
	}
	return sid, nil
}

func windowsTokenOwnerAndDefaults(token windows.Token, user string, acl []byte) error {
	buffer, err := windowsTokenInfo(token, windows.TokenUser)
	if err != nil || len(buffer) < 8 {
		return ErrSessionUnknown
	}
	sid, err := windowsBufferSID(buffer, uintptr(binary.LittleEndian.Uint64(buffer)))
	if err != nil || sid.String() != user {
		return store.ErrRoleSession
	}
	buffer, err = windowsTokenInfo(token, windows.TokenPrivileges)
	if err != nil || len(buffer) < 4 {
		return ErrSessionUnknown
	}
	count := binary.LittleEndian.Uint32(buffer)
	if count != 2 || len(buffer) < 4+int(count)*12 {
		return store.ErrRoleSession
	}
	seen := map[uint32]bool{}
	for i := range count {
		offset := 4 + int(i)*12
		low, high, flags := binary.LittleEndian.Uint32(buffer[offset:]), binary.LittleEndian.Uint32(buffer[offset+4:]), binary.LittleEndian.Uint32(buffer[offset+8:])
		if high != 0 || seen[low] || low != 23 && low != 33 || low == 23 && flags != 3 || low == 33 && flags != 0 {
			return store.ErrRoleSession
		}
		seen[low] = true
	}
	buffer, err = windowsTokenInfo(token, windows.TokenDefaultDacl)
	if err != nil || len(buffer) < 8 {
		return ErrSessionUnknown
	}
	address := uintptr(binary.LittleEndian.Uint64(buffer))
	ptr := windowsSpan(buffer, address, unsafe.Sizeof(windows.ACL{}))
	if ptr == nil {
		return ErrSessionUnknown
	}
	size := *(*uint16)(unsafe.Add(ptr, 2))
	if size > 4096 || windowsSpan(buffer, address, uintptr(size)) == nil || !bytes.Equal(windowsACLBytes((*windows.ACL)(ptr)), acl) {
		return store.ErrRoleSession
	}
	return nil
}

// Win32k 禁用的目标不能初始化 USER32，不能用远程线程的零句柄认定桌面。
// 核父端持有的原桌面对象；目标参数及 Win32k/Job 限制由原进程另行核实。
func windowsVerifyDesktop(desktop windows.Handle, expected, user, sid string) error {
	if desktop == 0 || expected == "" {
		return ErrSessionUnknown
	}
	var name [256]uint16
	var size uint32
	ok, _, _ := desktopAPI.NewProc("GetUserObjectInformationW").Call(uintptr(desktop), 2, uintptr(unsafe.Pointer(&name[0])), unsafe.Sizeof(name), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || size < 2 || size%2 != 0 || size > uint32(unsafe.Sizeof(name)) || windows.UTF16ToString(name[:size/2]) != expected {
		return store.ErrRoleSession
	}
	actual, err := windows.GetSecurityInfo(desktop, windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.LABEL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	// CreateDesktop 将 GENERIC_ALL 映射为 DESKTOP_ALL_ACCESS。
	wanted, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;0xf01ff;;;%s)(A;;0xf01ff;;;%s)S:(ML;;NW;;;LW)", user, sid))
	if err != nil {
		return err
	}
	acl, _, aclErr := actual.DACL()
	label, _, labelErr := actual.SACL()
	wantACL, _, _ := wanted.DACL()
	wantLabel, _, _ := wanted.SACL()
	control, _, controlErr := actual.Control()
	if aclErr != nil || labelErr != nil || controlErr != nil || control&windows.SE_DACL_PROTECTED == 0 || acl == nil || label == nil || !bytes.Equal(windowsACLBytes(acl), windowsACLBytes(wantACL)) || !bytes.Equal(windowsACLBytes(label), windowsACLBytes(wantLabel)) {
		return store.ErrRoleSession
	}
	return nil
}
func windowsVerifyToken(token windows.Token, expectedSID string) error {
	if err := windowsTokenDWORD(token, 29, 1); err != nil {
		return launchFailure("windows_token_appcontainer", err, nil)
	}
	if err := windowsTokenDWORD(token, windows.TokenElevation, 0); err != nil {
		return launchFailure("windows_token_elevation", err, nil)
	}
	buffer, err := windowsTokenInfo(token, 30)
	if err != nil {
		return launchFailure("windows_token_capabilities", err, nil)
	}
	if len(buffer) < 24 || binary.LittleEndian.Uint32(buffer) != 1 {
		return launchFailure("windows_token_capability_count", store.ErrRoleSession, nil)
	}
	capability, err := windowsBufferSID(buffer, uintptr(binary.LittleEndian.Uint64(buffer[8:])))
	registry, registryErr := windowsRegistryCapability()
	if err != nil || registryErr != nil || capability.String() != registry.String() || binary.LittleEndian.Uint32(buffer[16:])&windows.SE_GROUP_ENABLED == 0 {
		return launchFailure("windows_token_capability_identity", store.ErrRoleSession, nil)
	}
	for _, class := range []uint32{31, windows.TokenIntegrityLevel} {
		buffer, err = windowsTokenInfo(token, class)
		if err != nil {
			return launchFailure("windows_token_sid", err, nil)
		}
		if len(buffer) < 8 {
			return ErrSessionUnknown
		}
		sid, err := windowsBufferSID(buffer, uintptr(binary.LittleEndian.Uint64(buffer)))
		if err != nil {
			return err
		}
		if class == 31 {
			if sid.String() != expectedSID {
				return launchFailure("windows_token_package", store.ErrRoleSession, nil)
			}
		} else if sid.String() != "S-1-16-4096" {
			return launchFailure("windows_token_integrity", store.ErrRoleSession, nil)
		}
	}
	buffer, err = windowsTokenInfo(token, 39)
	if err != nil {
		return launchFailure("windows_token_security_attributes", err, nil)
	}
	type attribute struct {
		Name           windowsUnicode
		Type, Reserved uint16
		Flags, Count   uint32
		Values         uintptr
	}
	type attributes struct {
		Version, Reserved uint16
		Count             uint32
		Values            uintptr
	}
	if len(buffer) < int(unsafe.Sizeof(attributes{})) {
		return ErrSessionUnknown
	}
	info := *(*attributes)(unsafe.Pointer(&buffer[0]))
	if info.Version != 1 || info.Count == 0 || info.Count > 64 {
		return store.ErrRoleSession
	}
	ptr := windowsSpan(buffer, info.Values, uintptr(info.Count)*unsafe.Sizeof(attribute{}))
	if ptr == nil {
		return ErrSessionUnknown
	}
	found := 0
	for _, a := range unsafe.Slice((*attribute)(ptr), int(info.Count)) {
		name, err := windowsUnicodeText(buffer, a.Name)
		if err != nil {
			return err
		}
		if name != "WIN://NOALLAPPPKG" {
			continue
		}
		value := windowsSpan(buffer, a.Values, 8)
		if a.Count != 1 || a.Type != 2 && a.Type != 6 || value == nil || *(*uint64)(value) != 1 {
			return launchFailure("windows_token_optout_value", store.ErrRoleSession, nil)
		}
		found++
	}
	if found != 1 {
		return launchFailure("windows_token_optout_missing", store.ErrRoleSession, nil)
	}
	return nil
}

func windowsReadMemory(process windows.Handle, address uintptr, size int) ([]byte, error) {
	if address == 0 || size < 1 || size > 128<<10 {
		return nil, ErrSessionUnknown
	}
	buffer := make([]byte, size)
	var read uintptr
	err := windows.ReadProcessMemory(process, address, &buffer[0], uintptr(size), &read)
	if err != nil || read != uintptr(size) {
		return nil, ErrSessionUnknown
	}
	return buffer, nil
}
func windowsRemoteString(process windows.Handle, length uint16, address uintptr) (string, error) {
	if length == 0 {
		return "", nil
	}
	if length%2 != 0 {
		return "", ErrSessionUnknown
	}
	b, err := windowsReadMemory(process, address, int(length))
	if err != nil {
		return "", err
	}
	return string(utf16.Decode(unsafe.Slice((*uint16)(unsafe.Pointer(&b[0])), len(b)/2))), nil
}
func windowsEnvironmentKey(items []string) (string, error) {
	copy := append([]string(nil), items...)
	seen := map[string]bool{}
	for _, value := range copy {
		key, _, ok := strings.Cut(value, "=")
		if !ok || key == "" || seen[strings.ToUpper(key)] {
			return "", ErrSessionUnknown
		}
		seen[strings.ToUpper(key)] = true
	}
	sort.Strings(copy)
	return launchDigest(copy), nil
}
func (ep *windowsEndpoint) parameters() error {
	var basic windows.PROCESS_BASIC_INFORMATION
	if err := windows.NtQueryInformationProcess(ep.process, windows.ProcessBasicInformation, unsafe.Pointer(&basic), uint32(unsafe.Sizeof(basic)), nil); err != nil {
		return launchFailure("windows_process_parameters", err, nil)
	}
	peb, err := windowsReadMemory(ep.process, uintptr(unsafe.Pointer(basic.PebBaseAddress))+0x20, 8)
	if err != nil {
		return err
	}
	address := uintptr(binary.LittleEndian.Uint64(peb))
	params, err := windowsReadMemory(ep.process, address, 0xd0)
	if err != nil {
		return err
	}
	for i, offset := range []int{0x20, 0x28, 0x30} {
		h := windows.Handle(binary.LittleEndian.Uint64(params[offset:]))
		if h != ep.standard[i] {
			return launchFailure("windows_standard_handles", store.ErrRoleSession, nil)
		}
		var local windows.Handle
		if err = windows.DuplicateHandle(ep.process, h, windows.CurrentProcess(), &local, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return err
		}
		same := windowsSamePipe(local, ep.pipeProof[i])
		_ = windows.CloseHandle(local)
		if !same {
			return launchFailure("windows_pipe_object", store.ErrRoleSession, nil)
		}
	}
	for _, item := range []struct {
		offset int
		wanted string
	}{{0x38, ep.directory}, {0x70, ep.command}, {0xc0, ep.desktopName}} {
		length := binary.LittleEndian.Uint16(params[item.offset:])
		ptr := uintptr(binary.LittleEndian.Uint64(params[item.offset+8:]))
		got, err := windowsRemoteString(ep.process, length, ptr)
		if item.offset == 0x38 {
			got = filepath.Clean(got)
		}
		if item.offset == 0xc0 && strings.EqualFold(got, "WinSta0\\"+ep.desktopName) {
			got = ep.desktopName
		}
		if err != nil || got != item.wanted {
			stage := "windows_command_line"
			if item.offset == 0x38 {
				stage = "windows_current_directory"
			}
			if item.offset == 0xc0 {
				stage = "windows_desktop_parameter"
			}
			return launchFailure(stage, store.ErrRoleSession, nil)
		}
	}
	envAddress := uintptr(binary.LittleEndian.Uint64(params[0x80:]))
	actual, err := windowsEnvironment(ep.process, envAddress)
	if err != nil {
		return err
	}
	key, err := windowsEnvironmentKey(actual)
	wanted, wantErr := windowsEnvironmentKey(ep.physicalEnvironment)
	if err != nil || wantErr != nil || key != wanted {
		return launchFailure("windows_process_environment", store.ErrRoleSession, nil)
	}
	return nil
}

func windowsEnvironment(process windows.Handle, envAddress uintptr) ([]string, error) {
	type region struct {
		Base, Allocation     uintptr
		AllocationProtect    uint32
		Partition            uint16
		Padding              uint16
		Size                 uintptr
		State, Protect, Type uint32
		Padding2             uint32
	}
	var memory region
	got, _, _ := winKernel.NewProc("VirtualQueryEx").Call(uintptr(process), envAddress, uintptr(unsafe.Pointer(&memory)), unsafe.Sizeof(memory))
	if got != unsafe.Sizeof(memory) || envAddress < memory.Base || envAddress-memory.Base >= memory.Size {
		return nil, ErrSessionUnknown
	}
	size := memory.Size - (envAddress - memory.Base)
	if size > 128<<10 {
		size = 128 << 10
	}
	buffer, err := windowsReadMemory(process, envAddress, int(size))
	if err != nil {
		return nil, err
	}
	end := -1
	for i := 0; i+3 < len(buffer); i += 2 {
		if buffer[i] == 0 && buffer[i+1] == 0 && buffer[i+2] == 0 && buffer[i+3] == 0 {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, ErrSessionUnknown
	}
	actual := string(utf16.Decode(unsafe.Slice((*uint16)(unsafe.Pointer(&buffer[0])), end/2)))
	return strings.Split(actual, "\x00"), nil
}

func (ep *windowsEndpoint) verify(sid string) error {
	if ep == nil || ep.result().Confirmed {
		return ErrSessionUnknown
	}
	pid, err := windows.GetProcessId(ep.process)
	if err != nil || pid != ep.pid {
		return store.ErrRoleSession
	}
	var created, exit, kernel, user windows.Filetime
	if err = windows.GetProcessTimes(ep.process, &created, &exit, &kernel, &user); err != nil || created != ep.created {
		return store.ErrRoleSession
	}
	var image [32768]uint16
	size := uint32(len(image))
	if err = windows.QueryFullProcessImageName(ep.process, 0, &image[0], &size); err != nil || size == 0 || size > uint32(len(image)) || windows.UTF16ToString(image[:size]) != ep.image {
		return launchFailure("windows_actual_image", store.ErrRoleSession, nil)
	}
	var token windows.Token
	if err = windows.OpenProcessToken(ep.process, windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	if err = windowsVerifyToken(token, sid); err != nil {
		return err
	}
	if err = windowsTokenOwnerAndDefaults(token, ep.user, ep.defaultACL); err != nil {
		return launchFailure("windows_token_owner_defaults", err, nil)
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err = windows.QueryInformationJobObject(ep.job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)), nil); err != nil || limits.BasicLimitInformation.LimitFlags != windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS || limits.BasicLimitInformation.ActiveProcessLimit != 1 {
		return launchFailure("windows_job_limits", store.ErrRoleSession, nil)
	}
	var list struct {
		Assigned, Count uint32
		IDs             [2]uintptr
	}
	if err = windows.QueryInformationJobObject(ep.job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil || list.Assigned != 1 || list.Count != 1 || list.IDs[0] != uintptr(ep.pid) {
		return launchFailure("windows_job_membership", store.ErrRoleSession, nil)
	}
	var ui windows.JOBOBJECT_BASIC_UI_RESTRICTIONS
	if err = windows.QueryInformationJobObject(ep.job, windows.JobObjectBasicUIRestrictions, uintptr(unsafe.Pointer(&ui)), uint32(unsafe.Sizeof(ui)), nil); err != nil || ui.UIRestrictionsClass != 0xff {
		return launchFailure("windows_ui_limits", store.ErrRoleSession, nil)
	}
	for _, item := range []struct {
		policy uint32
		bits   uint32
	}{{2, 1}, {4, 1}, {6, 1}, {10, 3}, {13, 1}} {
		var value uint32
		ok, _, _ := winKernel.NewProc("GetProcessMitigationPolicy").Call(uintptr(ep.process), uintptr(item.policy), uintptr(unsafe.Pointer(&value)), unsafe.Sizeof(value))
		if ok == 0 || value&item.bits != item.bits {
			return launchFailure(fmt.Sprintf("windows_mitigation_%d", item.policy), store.ErrRoleSession, nil)
		}
	}
	return ep.parameters()
}

func (p *windowsPair) verify(ctx context.Context, in SessionLaunch, s SessionProcess) (ProcessEvidence, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cleaned || ctx.Err() != nil {
		return ProcessEvidence{}, ErrSessionUnknown
	}
	if err := windowsVerifyDesktop(p.desktop, p.desktopName, p.user, p.sid); err != nil {
		return ProcessEvidence{}, launchFailure("windows_private_desktop", err, nil)
	}
	if p.role == nil || p.bridge == nil || s.PID != int(p.role.pid) || s.BridgePID != int(p.bridge.pid) || in.Identity != p.launch.Identity || s.Identity != in.Identity || in.Directory != p.launch.Directory || s.Input != p.role.input || s.Output != p.role.output || s.Errors != p.role.errors || s.BridgeInput != p.bridge.output || s.BridgeOutput != p.bridge.input {
		return ProcessEvidence{}, store.ErrRoleSession
	}
	for path, id := range p.paths {
		current, err := directoryID(path)
		if err != nil || current != id || sessionPrivateDir(path) != nil {
			return ProcessEvidence{}, ErrSessionDirectory
		}
	}
	if err := p.role.verify(p.sid); err != nil {
		return ProcessEvidence{}, err
	}
	if err := p.bridge.verify(p.sid); err != nil {
		return ProcessEvidence{}, err
	}
	e := ProcessEvidence{Identity: in.Identity, PID: s.PID, HandleRef: p.role.handle, ImageDigest: p.config.Spec.ImageDigest, ConfigDigest: p.config.Spec.ConfigDigest, Directory: in.Directory, EnvironmentDigest: launchDigest(in.Environment), ArgumentsDigest: launchDigest(in.Arguments), IsolationRevision: p.config.Spec.IsolationRevision, Restricted: true, Running: true,
		BridgeIdentity: in.Identity, BridgePID: s.BridgePID, BridgeRolePID: s.PID, BridgeHandleRef: p.bridge.handle, BridgeRoleHandleRef: p.role.handle, RolePipeRef: Digest([]byte(strings.Join(p.role.pipeNames[:], "\x00"))), BridgePipeRef: Digest([]byte(strings.Join(p.bridge.pipeNames[:], "\x00"))), BridgeImageDigest: p.config.Spec.BridgeImageDigest, BridgeArgumentsDigest: p.config.Spec.BridgeArgumentsDigest, BridgeRevision: p.config.Spec.BridgeRevision, BridgeRunning: true, BuiltinToolsDisabled: true}
	e.Egress = RunEgressEvidence{Purpose: LaunchNoAccount, HandleRef: e.HandleRef, NoModel: true, NetworkDisabled: true}
	if p.config.Spec.Purpose != LaunchNoAccount {
		var err error
		e.Egress, err = p.config.VerifyEgress(ctx, cloneLaunch(in), e.HandleRef)
		if err != nil {
			return ProcessEvidence{}, err
		}
		e.Egress.NetworkDisabled = true
	}
	return e, nil
}
