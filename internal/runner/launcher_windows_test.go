package runner

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"
)

func TestB19WindowsSharedProbeFixture(t *testing.T) {
	if len(os.Args) != 5 || os.Args[2] != "b19-shared" {
		return
	}
	_, readErr := os.ReadFile(os.Args[3])
	pipe, _ := windows.UTF16PtrFromString(os.Args[4])
	handle, pipeErr := windows.CreateFile(pipe, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if pipeErr == nil {
		var wrote uint32
		pipeErr = windows.WriteFile(handle, []byte("unapproved"), &wrote, nil)
		_ = windows.CloseHandle(handle)
	}
	b, _ := json.Marshal(map[string]bool{"shared-read": readErr == nil, "shared-denied": os.IsPermission(readErr), "pipe-denied": pipeErr == windows.ERROR_ACCESS_DENIED})
	fmt.Fprintln(os.Stdout, string(b))
	os.Exit(0)
}

// 独立普通 AppContainer 正对照，只运行上面的合成读探针，不调用生产放行分支。
func b19SharedControl(t *testing.T, p *windowsPair, args []string) *windowsEndpoint {
	t.Helper()
	ep := &windowsEndpoint{image: filepath.Join(p.bin, "role.exe"), done: make(chan struct{})}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer write.Close()
	ep.output = read
	ep.input, ep.errors = read, read
	// 不向探针提供可读的输入；三个标准句柄都指向本次原输出管道。
	var inherited windows.Handle
	if err = windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(write.Fd()), windows.CurrentProcess(), &inherited, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(inherited)
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		t.Fatal(err)
	}
	defer attrs.Delete()
	sid, err := windows.StringToSid(p.sid)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := windowsRegistryCapability()
	if err != nil {
		t.Fatal(err)
	}
	capability := windows.SIDAndAttributes{Sid: registry, Attributes: windows.SE_GROUP_ENABLED}
	caps := windowsSecurityCapabilities{SID: sid, Capabilities: &capability, Count: 1}
	if err = attrs.Update(winSecurityCaps, unsafe.Pointer(&caps), unsafe.Sizeof(caps)); err != nil {
		t.Fatal(err)
	}
	if err = attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&inherited), unsafe.Sizeof(inherited)); err != nil {
		t.Fatal(err)
	}
	startup := windows.StartupInfoEx{StartupInfo: windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{})), Flags: windows.STARTF_USESTDHANDLES, StdInput: inherited, StdOutput: inherited, StdErr: inherited}, ProcThreadAttributeList: attrs.List()}
	startup.Desktop, _ = windows.UTF16PtrFromString(p.desktopName)
	application, _ := windows.UTF16PtrFromString(ep.image)
	command, _ := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{ep.image}, args...)))
	dir, _ := windows.UTF16PtrFromString(p.launch.Directory)
	block := utf16.Encode([]rune(strings.Join(sessionEnvironment(p.launch.Directory), "\x00") + "\x00\x00"))
	var pi windows.ProcessInformation
	if err = windows.CreateProcess(application, command, nil, nil, true, windows.CREATE_SUSPENDED|windows.DETACHED_PROCESS|windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT, &block[0], dir, &startup.StartupInfo, &pi); err != nil {
		t.Fatal(err)
	}
	ep.process, ep.thread, ep.pid = pi.Process, pi.Thread, pi.ProcessId
	p.role = ep
	go ep.wait()
	ep.job, err = windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.AssignProcessToJobObject(ep.job, ep.process); err != nil {
		t.Fatal(err)
	}
	ep.assigned = true
	var token windows.Token
	if err = windows.OpenProcessToken(ep.process, windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	proofErr := windowsVerifyToken(token, p.sid)
	_ = token.Close()
	var failure *LaunchError
	if !errors.As(proofErr, &failure) || failure.Diagnostic().Stage != "windows_token_optout_value" && failure.Diagnostic().Stage != "windows_token_optout_missing" {
		t.Fatal("普通 AppContainer 被误认 LPAC", proofErr)
	}
	if _, err = windows.ResumeThread(ep.thread); err != nil {
		t.Fatal(err)
	}
	return ep
}

func TestB19WindowsSharedResourcesAndPrivatePipe(t *testing.T) {
	root, err := AllowSessionRoot(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	image, err := b19FixtureImage(t)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := windowsPin(image, Digest(data))
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "shared-marker")
	if err = os.WriteFile(marker, []byte("synthetic shared application resource"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = windowsSetSecurity(marker, fmt.Sprintf("D:P(A;;FA;;;%s)(A;;GR;;;S-1-15-2-1)", user.User.Sid.String()), false); err != nil {
		t.Fatal(err)
	}
	pipeName := `\\.\pipe\sovra-b19-` + Digest([]byte(marker))[:24]
	pipePath, _ := windows.UTF16PtrFromString(pipeName)
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	server, err := windows.CreateNamedPipe(pipePath, windows.PIPE_ACCESS_INBOUND|windows.FILE_FLAG_FIRST_PIPE_INSTANCE, windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_NOWAIT|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, &sa)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(server)
	client, err := windows.CreateFile(pipePath, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal("私有假服务正对照不能连接", err)
	}
	var written uint32
	if err = windows.WriteFile(client, []byte("positive"), &written, nil); err != nil {
		t.Fatal(err)
	}
	_ = windows.CloseHandle(client)
	var positive [16]byte
	var received uint32
	if err = windows.ReadFile(server, positive[:], &received, nil); err != nil || string(positive[:received]) != "positive" {
		t.Fatal("私有假服务未实收正对照", received, err)
	}
	if err = windows.DisconnectNamedPipe(server); err != nil {
		t.Fatal(err)
	}
	for _, control := range []bool{true, false} {
		t.Run(fmt.Sprint("ordinary=", control), func(t *testing.T) {
			dir, lock, err := root.directory(fmt.Sprint("shared-", control), fmt.Sprint("shared-owner-", control))
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			p := &windowsPair{config: WindowsLaunchConfig{Root: root}, launch: SessionLaunch{Directory: dir, Environment: sessionEnvironment(dir)}}
			t.Cleanup(func() {
				_ = p.stop()
				if _, err := p.wait(); err != nil {
					t.Error("共享对照原对象清理", err)
				}
			})
			if err = p.prepare(pin, pin, nil); err != nil {
				t.Fatal(err)
			}
			args := []string{"-test.run=^TestB19WindowsSharedProbeFixture$", "b19-shared", marker, pipeName}
			var ep *windowsEndpoint
			if control {
				ep = b19SharedControl(t, p, args)
			} else {
				p.role, err = p.startEndpoint("role.exe", args)
				if err != nil {
					t.Fatal(err)
				}
				ep = p.role
				if _, err = windows.ResumeThread(ep.thread); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-ep.done:
			case <-time.After(5 * time.Second):
				t.Fatal("共享探针未退出")
			}
			// 原进程已退出，释放父端留作身份核验的写端副本，让原读端可靠结束。
			for _, i := range []int{1, 2} {
				if ep.pipeProof[i] != 0 {
					if err := windows.CloseHandle(ep.pipeProof[i]); err != nil {
						t.Fatal("原输出副本未关闭", err)
					}
					ep.pipeProof[i] = 0
				}
			}
			if exit := ep.result(); !exit.Confirmed || exit.Code != 0 {
				// 这里只运行明确的无账号合成探针，记录其原退出和有界 stderr。
				if ep.errors != ep.output {
					data, _ := io.ReadAll(io.LimitReader(ep.errors, 8192))
					t.Log("合成共享探针 stderr", string(data))
				}
				t.Fatalf("共享探针原退出错误：code=%#x confirmed=%v", exit.Code, exit.Confirmed)
			}
			var checks map[string]bool
			if err = json.NewDecoder(io.LimitReader(ep.output, 4096)).Decode(&checks); err != nil {
				t.Fatal("共享探针没有原输出", err)
			}
			if checks["shared-read"] != control || checks["shared-denied"] == control || !checks["pipe-denied"] {
				t.Fatal("共享应用组或私有服务限制错误", checks)
			}
		})
	}
	received = 0
	err = windows.ReadFile(server, positive[:], &received, nil)
	if received != 0 || err != windows.ERROR_PIPE_LISTENING && err != windows.ERROR_NO_DATA && err != windows.ERROR_PIPE_NOT_CONNECTED {
		t.Fatal("私有假服务收到未批准动作", received, err)
	}
}

func TestB19WindowsCleanupReconciliation(t *testing.T) {
	root, err := AllowSessionRoot(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	dir, lock, err := root.directory("reconcile", "reconcile-owner")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	image, err := b19FixtureImage(t)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := windowsPin(image, Digest(data))
	if err != nil {
		t.Fatal(err)
	}
	p := &windowsPair{config: WindowsLaunchConfig{Root: root}, launch: SessionLaunch{Directory: dir, Environment: sessionEnvironment(dir)}}
	var blocker windows.Handle
	t.Cleanup(func() {
		if blocker != 0 {
			_ = windows.CloseHandle(blocker)
		}
		_ = p.stop()
		_, _ = p.wait()
		if p.profile != "" {
			if err := p.cleanup(); err != nil {
				t.Error("原对象清理", err)
			}
		}
	})
	if err = p.prepare(pin, pin, nil); err != nil {
		t.Fatal(err)
	}
	p.role, err = p.startEndpoint("role.exe", []string{"-test.run=^TestB19WindowsInitializeFixture$", "b19-initialize"})
	if err != nil {
		t.Fatal(err)
	}
	var token windows.Token
	if err = windows.OpenProcessToken(p.role.process, windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	privileges, err := windowsTokenInfo(token, windows.TokenPrivileges)
	_ = token.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(privileges) < 4 || binary.LittleEndian.Uint32(privileges) > 16 {
		t.Fatal("原权限返回超界")
	}
	path, _ := windows.UTF16PtrFromString(filepath.Join(p.bin, "role.exe"))
	blocker, err = windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = windows.ResumeThread(p.role.thread); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.role.done:
	case <-time.After(5 * time.Second):
		t.Fatal("原退出超时")
	}
	s := p.process()
	code, waitErr := s.Wait()
	exit := sessionProcessExit(s, code, waitErr)
	if waitErr == nil || exit.Confirmed || !exit.Role.Confirmed || exit.Role.Code != 17 {
		t.Fatalf("清理失败必须保留占用及原退出：code=%d err=%v exit=%+v", code, waitErr, exit)
	}
	if _, err = s.LookupExit(context.Background()); err == nil {
		t.Fatal("阻断未解除即释放")
	}
	if err = windows.CloseHandle(blocker); err != nil {
		t.Fatal(err)
	}
	blocker = 0
	exit, err = s.LookupExit(context.Background())
	if err != nil || !exit.Confirmed || exit.Role.Code != 17 {
		t.Fatalf("不能核对原退出并接续清理：exit=%+v err=%v", exit, err)
	}
	if p.profile != "" || p.desktop != 0 || p.role.process != 0 || p.role.job != 0 {
		t.Fatal("原系统对象未清理")
	}
	if _, err = s.LookupExit(context.Background()); err != nil {
		t.Fatal("重复核对不是幂等的", err)
	}
}

func TestB19WindowsPipeIdentity(t *testing.T) {
	input, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer output.Close()
	var original windows.Handle
	if err = windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(input.Fd()), windows.CurrentProcess(), &original, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(original)
	if !windowsSamePipe(windows.Handle(input.Fd()), original) || windowsSamePipe(windows.Handle(output.Fd()), original) {
		t.Fatal("未区分原管道对象及相反端点")
	}
	other, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	defer writer.Close()
	if windowsSamePipe(windows.Handle(other.Fd()), original) {
		t.Fatal("接受其他管道对象")
	}
}

func TestB19WindowsInitializeFixture(t *testing.T) {
	if len(os.Args) > 2 && os.Args[2] == "b19-initialize" {
		os.Exit(17)
	}
}

func TestB19WindowsDesktopConstraints(t *testing.T) {
	root, err := AllowSessionRoot(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	dir, lock, err := root.directory("desktop", "desktop-owner")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	image, err := b19FixtureImage(t)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := windowsPin(image, Digest(data))
	if err != nil {
		t.Fatal(err)
	}
	p := &windowsPair{config: WindowsLaunchConfig{Root: root}, launch: SessionLaunch{Directory: dir, Environment: sessionEnvironment(dir)}}
	t.Cleanup(func() {
		_ = p.stop()
		if _, err := p.wait(); err != nil {
			t.Error("原桌面对象清理", err)
		}
	})
	if err = p.prepare(pin, pin, nil); err != nil {
		t.Fatal(err)
	}
	originalName := p.desktopName
	originalSD, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;0xf01ff;;;%s)(A;;0xf01ff;;;%s)S:(ML;;NW;;;LW)", p.user, p.sid))
	if err != nil {
		t.Fatal(err)
	}
	set := func(sd *windows.SECURITY_DESCRIPTOR) {
		t.Helper()
		acl, _, err := sd.DACL()
		if err != nil {
			t.Fatal(err)
		}
		label, _, err := sd.SACL()
		if err != nil {
			t.Fatal(err)
		}
		if err := windows.SetSecurityInfo(p.desktop, windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION|windows.LABEL_SECURITY_INFORMATION, nil, nil, acl, label); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"name", "acl", "integrity"} {
		t.Run(mode, func(t *testing.T) {
			defer func() { p.desktopName = originalName; set(originalSD) }()
			if mode == "name" {
				p.desktopName += "-other"
			} else {
				access, integrity := "0xf01ff", "LW"
				if mode == "acl" {
					access = "RC"
				} else {
					integrity = "ME"
				}
				sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;0xf01ff;;;%s)(A;;%s;;;%s)S:(ML;;NW;;;%s)", p.user, access, p.sid, integrity))
				if err != nil {
					t.Fatal(err)
				}
				set(sd)
			}
			ep, err := p.startEndpoint("role.exe", []string{"-test.run=^TestB19WindowsInitializeFixture$", "b19-initialize"})
			if ep != nil {
				p.role = ep
				t.Fatal("桌面不符仍创建了端点", err)
			}
			var failure *LaunchError
			if !errors.As(err, &failure) || failure.Diagnostic().Stage != "windows_private_desktop" {
				t.Fatal("桌面不符未在创建前拒绝", err)
			}
		})
	}
	p.role, err = p.startEndpoint("role.exe", []string{"-test.run=^TestB19WindowsInitializeFixture$", "b19-initialize"})
	if err != nil {
		t.Fatal("核准的原桌面不能正常启动", err)
	}
	if _, err = windows.ResumeThread(p.role.thread); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.role.done:
	case <-time.After(5 * time.Second):
		t.Fatal("原桌面正例未退出")
	}
	if exit := p.role.result(); !exit.Confirmed || exit.Code != 17 {
		t.Fatal("原桌面正例退出错误", exit)
	}
}

func TestB19WindowsRuntimeInitialization(t *testing.T) {
	root, err := AllowSessionRoot(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	dir, lock, err := root.directory("initialize", "initialize-owner")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	image, err := b19FixtureImage(t)
	if err != nil {
		t.Fatal(err)
	}
	if value := os.Getenv("SOVRA_B19_NATIVE_INIT_IMAGE"); value != "" {
		image = value
	}
	data, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := windowsPin(image, Digest(data))
	if err != nil {
		t.Fatal(err)
	}
	p := &windowsPair{config: WindowsLaunchConfig{Root: root}, launch: SessionLaunch{Directory: dir, Environment: sessionEnvironment(dir)}}
	t.Cleanup(func() {
		_ = p.stop()
		if _, err := p.wait(); err != nil {
			t.Error("原合成初始化清理", err)
		}
	})
	if err = p.prepare(pin, pin, nil); err != nil {
		t.Fatal(err)
	}
	p.role, err = p.startEndpoint("role.exe", []string{"-test.run=^TestB19WindowsInitializeFixture$", "b19-initialize"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = windows.ResumeThread(p.role.thread); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.role.done:
	case <-time.After(5 * time.Second):
		t.Fatal("原进程初始化未结束")
	}
	exit := p.role.result()
	if !exit.Confirmed || exit.Code != 17 {
		t.Fatalf("未到达合成入口，原退出=%#x 确认=%v", exit.Code, exit.Confirmed)
	}
}

func TestB19WindowsExcludesInheritedHandle(t *testing.T) {
	root, err := AllowSessionRoot(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	dir, lock, err := root.directory("handles", "handles-owner")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	image, err := b19FixtureImage(t)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := windowsPin(image, Digest(data))
	if err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	extra := windows.Handle(write.Fd())
	if err = windows.SetHandleInformation(extra, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		t.Fatal(err)
	}
	p := &windowsPair{config: WindowsLaunchConfig{Root: root}, launch: SessionLaunch{Directory: dir, Environment: sessionEnvironment(dir)}}
	t.Cleanup(func() {
		_ = p.stop()
		if _, err := p.wait(); err != nil {
			t.Error("原句柄反例清理", err)
		}
	})
	if err = p.prepare(pin, pin, nil); err != nil {
		t.Fatal(err)
	}
	p.role, err = p.startEndpoint("role.exe", []string{"-test.run=^TestB19WindowsInitializeFixture$", "b19-initialize"})
	if err != nil {
		t.Fatal(err)
	}
	var observed windows.Handle
	err = windows.DuplicateHandle(p.role.process, extra, windows.CurrentProcess(), &observed, 0, false, windows.DUPLICATE_SAME_ACCESS)
	if err != nil {
		if err != windows.ERROR_INVALID_HANDLE {
			t.Fatal("无法核对额外句柄", err)
		}
		return
	}
	defer windows.CloseHandle(observed)
	proc := winObjects.NewProc("CompareObjectHandles")
	if proc.Find() != nil {
		t.Fatal("缺少原句柄比较能力")
	}
	same, _, _ := proc.Call(uintptr(observed), uintptr(extra))
	if same != 0 {
		t.Fatal("继承了额外的原管道句柄")
	}
}

func TestB19WindowsOriginalEnvironment(t *testing.T) {
	root, err := AllowSessionRoot(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	dir, lock, err := root.directory("environment", "environment-owner")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	image, err := b19FixtureImage(t)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := windowsPin(image, Digest(data))
	if err != nil {
		t.Fatal(err)
	}
	p := &windowsPair{config: WindowsLaunchConfig{Root: root}, launch: SessionLaunch{Directory: dir, Environment: sessionEnvironment(dir)}}
	t.Cleanup(func() {
		_ = p.stop()
		if _, err := p.wait(); err != nil {
			t.Error("原合成环境清理", err)
		}
	})
	if err = p.prepare(pin, pin, nil); err != nil {
		t.Fatal(err)
	}
	p.role, err = p.startEndpoint("role.exe", []string{"-test.run=^TestB19WindowsPipeIdentity$"})
	if p.role == nil {
		t.Fatal(err)
	}
	creationErr := err
	var basic windows.PROCESS_BASIC_INFORMATION
	if err = windows.NtQueryInformationProcess(p.role.process, windows.ProcessBasicInformation, unsafe.Pointer(&basic), uint32(unsafe.Sizeof(basic)), nil); err != nil {
		t.Fatal(err)
	}
	peb, err := windowsReadMemory(p.role.process, uintptr(unsafe.Pointer(basic.PebBaseAddress))+0x20, 8)
	if err != nil {
		t.Fatal(err)
	}
	params, err := windowsReadMemory(p.role.process, uintptr(binary.LittleEndian.Uint64(peb)), 0x88)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := windowsEnvironment(p.role.process, uintptr(binary.LittleEndian.Uint64(params[0x80:])))
	if err != nil {
		t.Fatal(err)
	}
	wanted := map[string]string{}
	for _, value := range p.role.physicalEnvironment {
		key, value, _ := strings.Cut(value, "=")
		wanted[key] = value
	}
	for _, value := range actual {
		key, value, _ := strings.Cut(value, "=")
		if expected, exists := wanted[key]; !exists {
			t.Error("新增环境键", key)
		} else if value != expected {
			rel, relErr := filepath.Rel(p.launch.Directory, value)
			t.Error("环境键值变化", key, "原角色相对路径", strings.ReplaceAll(rel, strings.ToLower(p.profile), "<本次配置>"), "路径核对", relErr == nil)
		}
		delete(wanted, key)
	}
	for key := range wanted {
		t.Error("缺失环境键", key)
	}
	if creationErr != nil {
		t.Fatal(creationErr)
	}
}
