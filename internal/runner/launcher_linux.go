package runner

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"sovra/internal/store"
)

const linuxLauncherFlag = "--sovra-linux-launcher"

type linuxChildConfig struct {
	Root, Directory string
	Arguments       []string
}
type linuxReady struct {
	Stage      string
	SystemCode int
}
type linuxPinned struct {
	path, digest string
	info         os.FileInfo
}

func linuxPin(path, digest string) (linuxPinned, error) {
	info, err := launchImage(path, digest, nil)
	if err != nil {
		return linuxPinned{}, err
	}
	f, err := elf.Open(path)
	if err != nil {
		return linuxPinned{}, ErrSessionDisabled
	}
	defer f.Close()
	if f.Machine != elf.EM_X86_64 || f.Class != elf.ELFCLASS64 {
		return linuxPinned{}, ErrSessionDisabled
	}
	return linuxPinned{path, digest, info}, nil
}

func linuxStrings(items []string) bool {
	total := 0
	if len(items) > 128 {
		return false
	}
	for _, s := range items {
		total += len(s) + 1
		if strings.ContainsRune(s, 0) || total > MaxSessionFrameBytes {
			return false
		}
	}
	return true
}

// NewLinuxLauncher 没有默认镜像、账号发现或永久拒绝的替身分支。
// 配置只由受信宿主登记；系统隔离先于原版或测试镜像的执行。
func NewLinuxLauncher(c LinuxLaunchConfig) (ProcessLauncher, error) {
	if runtime.GOARCH != "amd64" || c.Root.check() != nil || !linuxStrings(c.RolePrefix) || !linuxStrings(c.BridgeArguments) || launchDigest(c.BridgeArguments) != c.Spec.BridgeArgumentsDigest || len(c.RuntimeFiles) > 32 || c.Spec.Purpose != LaunchNoAccount && c.VerifyEgress == nil {
		return nil, ErrSessionDisabled
	}
	c.RolePrefix = append([]string(nil), c.RolePrefix...)
	c.BridgeArguments = append([]string(nil), c.BridgeArguments...)
	c.RuntimeFiles = append([]LinuxRuntimeFile(nil), c.RuntimeFiles...)
	host, err := linuxPin(c.HostImagePath, c.HostImageDigest)
	if err != nil {
		return nil, launchFailure("linux_host_registration", err, nil)
	}
	image, err := linuxPin(c.Spec.ImagePath, c.Spec.ImageDigest)
	if err != nil {
		return nil, launchFailure("linux_image_registration", err, nil)
	}
	bridge, err := linuxPin(c.Spec.BridgeImagePath, c.Spec.BridgeImageDigest)
	if err != nil {
		return nil, launchFailure("linux_bridge_registration", err, nil)
	}
	libraries := make([]linuxPinned, 0, len(c.RuntimeFiles))
	seen := map[string]bool{}
	for _, lib := range c.RuntimeFiles {
		clean := filepath.Clean(lib.Destination)
		if clean != lib.Destination || !(strings.HasPrefix(clean, "/lib/") || strings.HasPrefix(clean, "/lib64/") || strings.HasPrefix(clean, "/usr/lib/") || strings.HasPrefix(clean, "/usr/lib64/")) || seen[clean] {
			return nil, ErrSessionDisabled
		}
		seen[clean] = true
		pin, err := linuxPin(lib.Source, lib.Digest)
		if err != nil {
			return nil, launchFailure("linux_runtime_registration", err, nil)
		}
		libraries = append(libraries, pin)
	}
	var active sync.Map
	create := func(ctx context.Context, in SessionLaunch) (SessionProcess, error) {
		// 协调 ELF 的加载也先于 seccomp，完整核对主管派生的环境，禁止额外
		// 加载器、代理、计费凭据和重复键在系统约束建立前进入启动过程。
		if launchDigest(in.Environment) != launchDigest(sessionEnvironment(in.Directory)) {
			return SessionProcess{}, launchFailure("linux_environment", ErrSessionDisabled, nil)
		}
		if c.Root.check() != nil || !strings.HasPrefix(in.Directory, c.Root.path+"/role-") || sessionPrivateDir(in.Directory) != nil || !linuxStrings(in.Arguments) || !linuxStrings(in.Environment) {
			return SessionProcess{}, ErrSessionDirectory
		}
		pair := &linuxPair{config: c, launch: cloneLaunch(in)}
		var creationErr error
		pair.role, creationErr = linuxStartEndpoint(ctx, c.Root, host, image, libraries, c.RuntimeFiles, in, append(append([]string(nil), c.RolePrefix...), in.Arguments...))
		if creationErr != nil {
			if pair.role == nil {
				return SessionProcess{}, creationErr
			}
			return pair.process(), creationErr
		}
		pair.bridge, creationErr = linuxStartEndpoint(ctx, c.Root, host, bridge, libraries, c.RuntimeFiles, in, c.BridgeArguments)
		p := pair.process()
		if creationErr != nil {
			return p, creationErr
		}
		active.Store(p.PID, pair)
		pair.release = func() { active.CompareAndDelete(p.PID, pair) }
		go func() {
			select {
			case <-ctx.Done():
				_ = pair.stop()
			case <-pair.role.done:
				_ = pair.stop()
			}
		}()
		go func() { _, _ = io.Copy(io.Discard, pair.bridge.errors) }()
		return p, nil
	}
	verify := func(ctx context.Context, in SessionLaunch, p SessionProcess) (ProcessEvidence, error) {
		item, ok := active.Load(p.PID)
		if !ok || ctx.Err() != nil {
			return ProcessEvidence{}, ErrSessionUnknown
		}
		return item.(*linuxPair).verify(ctx, in, p)
	}
	return NewTrustedLauncher(c.Spec, create, verify)
}

func linuxCopy(pin linuxPinned, target string) error {
	if _, err := launchImage(pin.path, pin.digest, pin.info); err != nil {
		return err
	}
	source, err := os.OpenFile(pin.path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil || !os.SameFile(pin.info, info) {
		return store.ErrRoleSession
	}
	if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0500)
	if err != nil {
		return err
	}
	_, err = io.Copy(output, io.LimitReader(source, 256<<20+1))
	closed := output.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	_, err = launchImage(target, pin.digest, nil)
	return err
}

type linuxEndpoint struct {
	mu                       sync.Mutex
	command                  *exec.Cmd
	pidfd                    int
	start, handle            string
	base, root, directory    string
	image, dirInfo, rootInfo os.FileInfo
	arguments, environment   []string
	input, output, errors    *os.File
	pipes                    [3]uint64
	namespaces               [5]string
	done                     chan struct{}
	exit                     EndpointExit
	waitErr                  error
}

func linuxPipe() (*os.File, *os.File, error) { return os.Pipe() }
func linuxInode(f *os.File) (uint64, error) {
	var st unix.Stat_t
	err := unix.Fstat(int(f.Fd()), &st)
	return st.Ino, err
}

func linuxStartEndpoint(ctx context.Context, root SessionRoot, host, image linuxPinned, libraries []linuxPinned, files []LinuxRuntimeFile, in SessionLaunch, args []string) (*linuxEndpoint, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	base, err := os.MkdirTemp(root.path, "native-")
	if err != nil {
		return nil, err
	}
	ep := &linuxEndpoint{pidfd: -1, base: base, root: filepath.Join(base, "root"), directory: in.Directory, arguments: append([]string{image.path}, args...), environment: append([]string(nil), in.Environment...), done: make(chan struct{})}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(base)
		}
	}()
	if err = linuxCopy(host, filepath.Join(base, "host")); err != nil {
		return nil, err
	}
	if err = linuxCopy(image, filepath.Join(ep.root, "image")); err != nil {
		return nil, err
	}
	for i, pin := range libraries {
		if err = linuxCopy(pin, filepath.Join(ep.root, strings.TrimPrefix(files[i].Destination, "/"))); err != nil {
			return nil, err
		}
	}
	if err = os.MkdirAll(filepath.Join(ep.root, strings.TrimPrefix(in.Directory, "/")), 0700); err != nil {
		return nil, err
	}
	ep.image, err = os.Stat(filepath.Join(ep.root, "image"))
	if err != nil {
		return nil, err
	}
	ep.rootInfo, err = os.Stat(ep.root)
	if err != nil {
		return nil, err
	}
	ep.dirInfo, err = os.Stat(in.Directory)
	if err != nil {
		return nil, err
	}
	dirFD, err := os.OpenFile(in.Directory, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer dirFD.Close()
	actual, err := dirFD.Stat()
	if err != nil || !os.SameFile(actual, ep.dirInfo) {
		return nil, ErrSessionDirectory
	}
	hostFD, err := os.Open(filepath.Join(base, "host"))
	if err != nil {
		return nil, err
	}
	defer hostFD.Close()
	configRead, configWrite, err := linuxPipe()
	if err != nil {
		return nil, err
	}
	defer configRead.Close()
	defer configWrite.Close()
	readyRead, readyWrite, err := linuxPipe()
	if err != nil {
		return nil, err
	}
	defer readyRead.Close()
	defer readyWrite.Close()
	inputRead, inputWrite, err := linuxPipe()
	if err != nil {
		return nil, err
	}
	defer inputRead.Close()
	outputRead, outputWrite, err := linuxPipe()
	if err != nil {
		inputWrite.Close()
		return nil, err
	}
	defer outputWrite.Close()
	errorRead, errorWrite, err := linuxPipe()
	if err != nil {
		inputWrite.Close()
		outputRead.Close()
		return nil, err
	}
	defer errorWrite.Close()
	ep.input, ep.output, ep.errors = inputWrite, outputRead, errorRead
	defer func() {
		if !started {
			inputWrite.Close()
			outputRead.Close()
			errorRead.Close()
		}
	}()
	for i, f := range []*os.File{inputWrite, outputRead, errorRead} {
		ep.pipes[i], err = linuxInode(f)
		if err != nil {
			return nil, err
		}
	}
	cmd := exec.Command("/proc/self/fd/5", linuxLauncherFlag)
	cmd.Env = ep.environment
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inputRead, outputWrite, errorWrite
	cmd.ExtraFiles = []*os.File{configRead, readyWrite, hostFD, dirFD}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWNET | unix.CLONE_NEWIPC,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Geteuid(), Size: 1}}, GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getegid(), Size: 1}}, GidMappingsEnableSetgroups: false}
	ep.command = cmd
	if err = cmd.Start(); err != nil {
		return nil, launchFailure("linux_creation", err, nil)
	}
	started = true
	_ = readyWrite.Close()
	ep.pidfd, err = unix.PidfdOpen(cmd.Process.Pid, 0)
	if err != nil {
		// 子进程仍阻塞在未写入的配置管道；它未执行目标镜像。
		configWrite.Close()
		_ = cmd.Process.Kill()
		waitErr := cmd.Wait()
		ep.exit = EndpointExit{Code: -1, Confirmed: cmd.ProcessState != nil}
		ep.waitErr = waitErr
		close(ep.done)
		return ep, launchFailure("linux_pidfd", err, nil)
	}
	ep.start, _, err = linuxCreation(cmd.Process.Pid)
	if err != nil {
		_ = ep.stop()
		go ep.wait()
		return ep, launchFailure("linux_creation_identity", err, nil)
	}
	ep.handle = "linux:" + Digest([]byte(fmt.Sprintf("%d:%s:%s", cmd.Process.Pid, ep.start, filepath.Base(base))))
	go ep.wait()
	go func() {
		select {
		case <-ctx.Done():
			_ = ep.stop()
		case <-ep.done:
		}
	}()
	if err = json.NewEncoder(configWrite).Encode(linuxChildConfig{ep.root, in.Directory, ep.arguments}); err != nil {
		return ep, launchFailure("linux_configuration", err, nil)
	}
	configWrite.Close()
	var note linuxReady
	ready := make(chan error, 1)
	readyDecoder := json.NewDecoder(io.LimitReader(readyRead, 4096))
	go func() { ready <- readyDecoder.Decode(&note) }()
	select {
	case err = <-ready:
		if err != nil {
			return ep, launchFailure("linux_setup", err, nil)
		}
	case <-ctx.Done():
		return ep, ctx.Err()
	case <-time.After(10 * time.Second):
		return ep, context.DeadlineExceeded
	}
	if note.Stage != "restricted" {
		return ep, launchFailure(note.Stage, syscall.Errno(note.SystemCode), nil)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		current, err := os.Stat(fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid))
		if err == nil && os.SameFile(current, ep.image) {
			break
		}
		select {
		case <-ep.done:
			var failed linuxReady
			if readyDecoder.Decode(&failed) == nil && failed.Stage != "restricted" && failed.SystemCode != 0 {
				return ep, launchFailure(failed.Stage, syscall.Errno(failed.SystemCode), nil)
			}
			return ep, launchFailure("linux_early_exit", ep.waitErr, nil)
		default:
		}
		if ctx.Err() != nil {
			return ep, ctx.Err()
		}
		if time.Now().After(deadline) {
			return ep, context.DeadlineExceeded
		}
		time.Sleep(time.Millisecond)
	}
	for i, ns := range []string{"user", "mnt", "pid", "net", "ipc"} {
		ep.namespaces[i], err = os.Readlink(fmt.Sprintf("/proc/%d/ns/%s", cmd.Process.Pid, ns))
		if err != nil {
			return ep, err
		}
	}
	return ep, nil
}

func (ep *linuxEndpoint) wait() {
	err := ep.command.Wait()
	ep.mu.Lock()
	ep.waitErr = err
	ep.exit = EndpointExit{Code: -1, Confirmed: ep.command.ProcessState != nil}
	if ep.command.ProcessState != nil {
		ep.exit.Code = ep.command.ProcessState.ExitCode()
	}
	ep.mu.Unlock()
	close(ep.done)
}
func (ep *linuxEndpoint) stop() error {
	if ep == nil {
		return nil
	}
	ep.mu.Lock()
	defer ep.mu.Unlock()
	if ep.exit.Confirmed {
		return nil
	}
	if ep.pidfd < 0 {
		return ErrSessionUnknown
	}
	err := unix.PidfdSendSignal(ep.pidfd, unix.SIGKILL, nil, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	return err
}
func (ep *linuxEndpoint) result() EndpointExit {
	if ep == nil {
		return EndpointExit{Code: 0, Confirmed: true}
	}
	ep.mu.Lock()
	defer ep.mu.Unlock()
	return ep.exit
}
func (ep *linuxEndpoint) cleanup(root SessionRoot) error {
	if ep == nil {
		return nil
	}
	ep.mu.Lock()
	defer ep.mu.Unlock()
	if !ep.exit.Confirmed {
		return ErrSessionUnknown
	}
	if ep.pidfd >= 0 {
		_ = unix.Close(ep.pidfd)
		ep.pidfd = -1
	}
	rel, err := filepath.Rel(root.path, ep.base)
	if err != nil || filepath.Dir(rel) != "." || !strings.HasPrefix(rel, "native-") {
		return ErrSessionDirectory
	}
	return os.RemoveAll(ep.base)
}

type linuxPair struct {
	config       LinuxLaunchConfig
	launch       SessionLaunch
	role, bridge *linuxEndpoint
	release      func()
	once         sync.Once
	waitErr      error
	code         int
}

func (p *linuxPair) stop() error                         { return errors.Join(p.role.stop(), p.bridge.stop()) }
func (p *linuxPair) exits() (EndpointExit, EndpointExit) { return p.role.result(), p.bridge.result() }
func (p *linuxPair) wait() (int, error) {
	p.once.Do(func() {
		<-p.role.done
		_ = p.stop()
		if p.bridge != nil {
			<-p.bridge.done
		}
		p.role.mu.Lock()
		p.code, p.waitErr = p.role.exit.Code, p.role.waitErr
		p.role.mu.Unlock()
		a, b := p.exits()
		if !a.Confirmed || !b.Confirmed {
			p.waitErr = ErrSessionUnknown
			return
		}
		p.waitErr = errors.Join(p.waitErr, p.role.cleanup(p.config.Root), p.bridge.cleanup(p.config.Root))
		if p.release != nil {
			p.release()
		}
	})
	return p.code, p.waitErr
}
func (p *linuxPair) process() SessionProcess {
	s := SessionProcess{Identity: p.launch.Identity, PID: p.role.command.Process.Pid, Input: p.role.input, Output: p.role.output, Errors: p.role.errors, Wait: p.wait, Stop: p.stop, ExitEvidence: p.exits}
	if p.bridge != nil {
		s.BridgePID = p.bridge.command.Process.Pid
		s.BridgeInput = p.bridge.output
		s.BridgeOutput = p.bridge.input
	}
	s.LookupExit = func(ctx context.Context) (ProcessExit, error) {
		if ctx.Err() != nil {
			return ProcessExit{}, ctx.Err()
		}
		a, b := p.exits()
		if !a.Confirmed || !b.Confirmed {
			return ProcessExit{}, ErrSessionUnknown
		}
		return ProcessExit{Code: a.Code, Confirmed: true, Role: a, Bridge: b}, nil
	}
	return s
}

func linuxRead(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxSessionFrameBytes+1))
	if err != nil || len(b) > MaxSessionFrameBytes {
		return nil, ErrSessionUnknown
	}
	return b, nil
}
func linuxCreation(pid int) (string, int, error) {
	b, err := linuxRead(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, err
	}
	end := bytes.LastIndexByte(b, ')')
	if end < 0 {
		return "", 0, ErrSessionUnknown
	}
	fields := strings.Fields(string(b[end+1:]))
	if len(fields) < 20 || fields[0] == "Z" {
		return "", 0, ErrSessionUnknown
	}
	parent, err := strconv.Atoi(fields[1])
	return fields[19], parent, err
}
func linuxRestricted(status []byte) bool {
	fields := map[string]string{}
	for _, line := range strings.Split(string(status), "\n") {
		key, value, ok := strings.Cut(line, ":")
		if ok {
			fields[key] = strings.TrimSpace(value)
		}
	}
	return fields["NoNewPrivs"] == "1" && fields["Seccomp"] == "2" && fields["CapEff"] == "0000000000000000" && fields["CapPrm"] == "0000000000000000" && fields["CapBnd"] == "0000000000000000"
}

func linuxMountView(data []byte, directory string) bool {
	seen := map[string]bool{}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			return false
		}
		point := unescape.Replace(fields[4])
		if point != "/" && point != directory || seen[point] {
			return false
		}
		flags := "," + fields[5] + ","
		if !strings.Contains(flags, ",nosuid,") || !strings.Contains(flags, ",nodev,") {
			return false
		}
		if point == "/" && !strings.Contains(flags, ",ro,") || point == directory && (!strings.Contains(flags, ",rw,") || !strings.Contains(flags, ",noexec,")) {
			return false
		}
		seen[point] = true
	}
	return len(seen) == 2
}

func (ep *linuxEndpoint) verify() error {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	if ep.pidfd < 0 || ep.exit.Confirmed {
		return ErrSessionUnknown
	}
	polls := []unix.PollFd{{Fd: int32(ep.pidfd), Events: unix.POLLIN}}
	if n, err := unix.Poll(polls, 0); err != nil || n != 0 {
		return ErrSessionUnknown
	}
	pid := ep.command.Process.Pid
	start, parent, err := linuxCreation(pid)
	if err != nil || start != ep.start || parent != os.Getpid() {
		return store.ErrRoleSession
	}
	for _, pair := range []struct {
		name string
		info os.FileInfo
	}{{"exe", ep.image}, {"root", ep.rootInfo}, {"cwd", ep.dirInfo}} {
		info, err := os.Stat(fmt.Sprintf("/proc/%d/%s", pid, pair.name))
		if err != nil || !os.SameFile(info, pair.info) {
			return store.ErrRoleSession
		}
	}
	for i, ns := range []string{"user", "mnt", "pid", "net", "ipc"} {
		current, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/%s", pid, ns))
		host, other := os.Readlink("/proc/self/ns/" + ns)
		if err != nil || other != nil || current != ep.namespaces[i] || current == host {
			return store.ErrRoleSession
		}
	}
	for name, expected := range map[string][]string{"cmdline": ep.arguments, "environ": ep.environment} {
		b, err := linuxRead(fmt.Sprintf("/proc/%d/%s", pid, name))
		if err != nil || string(b) != strings.Join(expected, "\x00")+"\x00" {
			return store.ErrRoleSession
		}
	}
	view, err := linuxRead(fmt.Sprintf("/proc/%d/mountinfo", pid))
	if err != nil || !linuxMountView(view, ep.directory) {
		return store.ErrRoleSession
	}
	for name, hostID := range map[string]int{"uid_map": os.Geteuid(), "gid_map": os.Getegid()} {
		mapping, err := linuxRead(fmt.Sprintf("/proc/%d/%s", pid, name))
		if err != nil || strings.Join(strings.Fields(string(mapping)), " ") != fmt.Sprintf("0 %d 1", hostID) {
			return store.ErrRoleSession
		}
	}
	tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil || len(tasks) == 0 || len(tasks) > 256 {
		return ErrSessionUnknown
	}
	for _, task := range tasks {
		b, err := linuxRead(fmt.Sprintf("/proc/%d/task/%s/status", pid, task.Name()))
		if err != nil || !linuxRestricted(b) {
			return store.ErrRoleSession
		}
	}
	for i := range ep.pipes {
		var st unix.Stat_t
		if unix.Stat(fmt.Sprintf("/proc/%d/fd/%d", pid, i), &st) != nil || st.Ino != ep.pipes[i] || st.Mode&unix.S_IFMT != unix.S_IFIFO {
			return store.ErrRoleSession
		}
	}
	if n, err := unix.Poll(polls, 0); err != nil || n != 0 {
		return ErrSessionUnknown
	}
	return nil
}
func (p *linuxPair) verify(ctx context.Context, in SessionLaunch, s SessionProcess) (ProcessEvidence, error) {
	if p.role == nil || p.bridge == nil || s.PID != p.role.command.Process.Pid || s.BridgePID != p.bridge.command.Process.Pid || in.Identity != p.launch.Identity || s.Identity != in.Identity || in.Directory != p.launch.Directory || s.Input != p.role.input || s.Output != p.role.output || s.Errors != p.role.errors || s.BridgeInput != p.bridge.output || s.BridgeOutput != p.bridge.input {
		return ProcessEvidence{}, store.ErrRoleSession
	}
	if err := p.role.verify(); err != nil {
		return ProcessEvidence{}, err
	}
	if err := p.bridge.verify(); err != nil {
		return ProcessEvidence{}, err
	}
	e := ProcessEvidence{Identity: in.Identity, PID: s.PID, HandleRef: p.role.handle, ImageDigest: p.config.Spec.ImageDigest, ConfigDigest: p.config.Spec.ConfigDigest, Directory: in.Directory, EnvironmentDigest: launchDigest(in.Environment), ArgumentsDigest: launchDigest(in.Arguments), IsolationRevision: p.config.Spec.IsolationRevision, Restricted: true, Running: true,
		BridgeIdentity: in.Identity, BridgePID: s.BridgePID, BridgeRolePID: s.PID, BridgeHandleRef: p.bridge.handle, BridgeRoleHandleRef: p.role.handle, RolePipeRef: fmt.Sprintf("pipe:%d:%d", p.role.pipes[0], p.role.pipes[1]), BridgePipeRef: fmt.Sprintf("pipe:%d:%d", p.bridge.pipes[0], p.bridge.pipes[1]), BridgeImageDigest: p.config.Spec.BridgeImageDigest, BridgeArgumentsDigest: p.config.Spec.BridgeArgumentsDigest, BridgeRevision: p.config.Spec.BridgeRevision, BridgeRunning: true, BuiltinToolsDisabled: true}
	e.Egress = RunEgressEvidence{Purpose: LaunchNoAccount, HandleRef: e.HandleRef, NoModel: true, NetworkDisabled: true}
	if p.config.Spec.Purpose != LaunchNoAccount {
		var err error
		e.Egress, err = p.config.VerifyEgress(ctx, cloneLaunch(in), e.HandleRef)
		if err != nil {
			return ProcessEvidence{}, err
		}
		// 本次原生边界始终禁直接网络；核验能力不能改写系统约束。
		e.Egress.NetworkDisabled = true
	}
	return e, nil
}

// LinuxLauncherChild 只在父端创建的独立 PID 1 中运行；不接受命令行路径。
// FD 3/4/5/6 分别为配置、就绪、已固定协调镜像和原会话目录。
func LinuxLauncherChild() (err error) {
	if len(os.Args) != 2 || os.Args[1] != linuxLauncherFlag || os.Getpid() != 1 {
		return ErrSessionDisabled
	}
	runtime.LockOSThread()
	stage := "linux_configuration"
	ready := os.NewFile(4, "ready")
	defer ready.Close()
	defer func() {
		if err != nil {
			var code syscall.Errno
			_ = errors.As(err, &code)
			_ = json.NewEncoder(ready).Encode(linuxReady{stage, int(code)})
		}
	}()
	configFile := os.NewFile(3, "configuration")
	var c linuxChildConfig
	decoder := json.NewDecoder(io.LimitReader(configFile, MaxSessionFrameBytes+1))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&c) != nil || !filepath.IsAbs(c.Root) || filepath.Clean(c.Root) != c.Root || !filepath.IsAbs(c.Directory) || filepath.Clean(c.Directory) != c.Directory || len(c.Arguments) < 1 || !linuxStrings(c.Arguments) {
		return ErrSessionDisabled
	}
	configFile.Close()
	stage = "linux_mount_private"
	if err = unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return err
	}
	stage = "linux_mount_root"
	if err = unix.Mount(c.Root, c.Root, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	target := filepath.Join(c.Root, strings.TrimPrefix(c.Directory, "/"))
	stage = "linux_mount_session"
	// 继承的 O_PATH 属于父端挂载树，不能直接作为新名称空间的 bind 源。
	// 按本名称空间路径挂载，前后都与原 FD 的 inode 核对，替换不执行镜像。
	var pinned, source, mounted unix.Stat_t
	if err = unix.Fstat(6, &pinned); err != nil {
		return err
	}
	if err = unix.Stat(c.Directory, &source); err != nil {
		return err
	}
	if source.Dev != pinned.Dev || source.Ino != pinned.Ino {
		return ErrSessionDirectory
	}
	if err = unix.Mount(c.Directory, target, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	if err = unix.Stat(target, &mounted); err != nil {
		return err
	}
	if mounted.Dev != pinned.Dev || mounted.Ino != pinned.Ino {
		return ErrSessionDirectory
	}
	stage = "linux_session_flags"
	if err = unix.Mount("", target, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return err
	}
	stage = "linux_root_flags"
	if err = unix.Mount("", c.Root, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
		return err
	}
	stage = "linux_chroot"
	if err = unix.Chroot(c.Root); err != nil {
		return err
	}
	stage = "linux_cwd"
	if err = unix.Chdir(c.Directory); err != nil {
		return err
	}
	stage = "linux_capabilities"
	// NOROOT/NOROOT_LOCKED，清除 exec 后重新取得 root 能力的可能。
	if err = unix.Prctl(unix.PR_SET_SECUREBITS, 3, 0, 0, 0); err != nil {
		return err
	}
	for cap := 0; cap < 64; cap++ {
		err = unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(cap), 0, 0, 0)
		if errors.Is(err, unix.EINVAL) {
			err = nil
			break
		}
		if err != nil {
			return err
		}
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	data := [2]unix.CapUserData{}
	if err = unix.Capset(&header, &data[0]); err != nil {
		return err
	}
	if err = unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	stage = "linux_seccomp"
	if err = linuxInstallFilter(); err != nil {
		return err
	}
	if err = json.NewEncoder(ready).Encode(linuxReady{"restricted", 0}); err != nil {
		return err
	}
	stage = "linux_descriptor_cleanup"
	if err = unix.CloseRange(3, 3, unix.CLOSE_RANGE_UNSHARE); err != nil {
		return err
	}
	if err = unix.CloseRange(5, uint(^uint32(0)), 0); err != nil {
		return err
	}
	unix.CloseOnExec(4)
	stage = "linux_exec"
	return unix.Exec("/image", c.Arguments, os.Environ())
}

func linuxFilter() []unix.SockFilter {
	load := uint16(unix.BPF_LD | unix.BPF_W | unix.BPF_ABS)
	ret := uint16(unix.BPF_RET | unix.BPF_K)
	eq := uint16(unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K)
	denied := uint32(unix.SECCOMP_RET_ERRNO) | uint32(unix.EPERM)
	f := []unix.SockFilter{{Code: load, K: 4}, {Code: eq, K: unix.AUDIT_ARCH_X86_64, Jt: 1}, {Code: ret, K: unix.SECCOMP_RET_KILL_PROCESS}, {Code: load, K: 0}, {Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, K: 0x40000000, Jf: 1}, {Code: ret, K: denied}}
	for _, number := range []uint32{unix.SYS_FORK, unix.SYS_VFORK, unix.SYS_SOCKET, unix.SYS_SOCKETPAIR, unix.SYS_CONNECT, unix.SYS_BIND, unix.SYS_LISTEN, unix.SYS_ACCEPT, unix.SYS_ACCEPT4, unix.SYS_SENDTO, unix.SYS_SENDMSG, unix.SYS_SENDMMSG, unix.SYS_RECVFROM, unix.SYS_RECVMSG, unix.SYS_RECVMMSG, unix.SYS_UNSHARE, unix.SYS_SETNS, unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_CHROOT, unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_NAME_TO_HANDLE_AT, unix.SYS_BPF, unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER, unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_USERFAULTFD, unix.SYS_PERF_EVENT_OPEN, unix.SYS_KILL, unix.SYS_TKILL, unix.SYS_FSOPEN, unix.SYS_FSCONFIG, unix.SYS_FSMOUNT, unix.SYS_FSPICK, unix.SYS_MOVE_MOUNT, unix.SYS_OPEN_TREE, unix.SYS_MOUNT_SETATTR, unix.SYS_MKNOD, unix.SYS_MKNODAT} {
		f = append(f, unix.SockFilter{Code: eq, K: number, Jf: 1}, unix.SockFilter{Code: ret, K: denied})
	}
	f = append(f, unix.SockFilter{Code: eq, K: unix.SYS_CLONE3, Jf: 1}, unix.SockFilter{Code: ret, K: uint32(unix.SECCOMP_RET_ERRNO) | uint32(unix.ENOSYS)})
	for _, number := range []uint32{unix.SYS_SHMGET, unix.SYS_SHMAT, unix.SYS_SHMDT, unix.SYS_SHMCTL, unix.SYS_SEMGET, unix.SYS_SEMOP, unix.SYS_SEMCTL, unix.SYS_SEMTIMEDOP, unix.SYS_MSGGET, unix.SYS_MSGSND, unix.SYS_MSGRCV, unix.SYS_MSGCTL} {
		f = append(f, unix.SockFilter{Code: eq, K: number, Jf: 1}, unix.SockFilter{Code: ret, K: denied})
	}
	required := uint32(unix.CLONE_VM | unix.CLONE_FILES | unix.CLONE_SIGHAND | unix.CLONE_THREAD)
	allowed := required | uint32(unix.CLONE_FS|unix.CLONE_SYSVSEM|unix.CLONE_SETTLS|unix.CLONE_PARENT_SETTID|unix.CLONE_CHILD_CLEARTID|unix.CLONE_CHILD_SETTID)
	block := []unix.SockFilter{{Code: load, K: 20}, {Code: eq, K: 0, Jt: 1}, {Code: ret, K: denied}, {Code: load, K: 16}, {Code: unix.BPF_ALU | unix.BPF_AND | unix.BPF_K, K: ^allowed}, {Code: eq, K: 0, Jt: 1}, {Code: ret, K: denied}, {Code: load, K: 16}, {Code: unix.BPF_ALU | unix.BPF_AND | unix.BPF_K, K: required}, {Code: eq, K: required, Jf: 1}, {Code: ret, K: unix.SECCOMP_RET_ALLOW}, {Code: ret, K: denied}}
	f = append(f, unix.SockFilter{Code: eq, K: unix.SYS_CLONE, Jf: uint8(len(block))})
	f = append(f, block...)
	f = append(f, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW})
	return f
}
func linuxInstallFilter() error {
	filter := linuxFilter()
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	result, _, code := unix.RawSyscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program)))
	runtime.KeepAlive(filter)
	if code != 0 {
		return code
	}
	if result != 0 {
		return ErrSessionDisabled
	}
	return nil
}
