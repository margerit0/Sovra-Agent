package runner

import (
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"sovra/internal/protocol"
)

const executableName = "process"
const processChildFlag = "--sovra-contained-child"

func protectDirectory(path string) error {
	var info syscall.Stat_t
	if err := syscall.Stat(path, &info); err != nil {
		return err
	}
	if info.Uid != uint32(os.Geteuid()) {
		return protocol.ErrDenied
	}
	return os.Chmod(path, 0700)
}

type nativeTree struct {
	command *exec.Cmd
	cgroup  string
	file    *os.File
	stat    syscall.Stat_t
}

func startNative(root, executable string, command ProcessCommand, input, output *os.File) (*nativeTree, error) {
	if len(command.Descendants) != 0 {
		return nil, protocol.ErrDenied
	}
	if err := copyLinuxRuntime(root, executable); err != nil {
		return nil, err
	}
	self, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(self)), "0::/") {
		return nil, protocol.ErrDenied
	}
	parent := filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(strings.TrimSpace(string(self)), "0::"))
	group := filepath.Join(parent, "sovra-"+filepath.Base(root))
	if err = os.Mkdir(group, 0700); err != nil {
		return nil, fmt.Errorf("独占 cgroup 委派不可用: %w", err)
	}
	file, err := os.OpenFile(group, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	n := &nativeTree{cgroup: group, file: file}
	if err = syscall.Fstat(int(file.Fd()), &n.stat); err != nil {
		file.Close()
		return nil, err
	}
	args := append([]string{processChildFlag, root}, command.Args...)
	cmd := exec.Command(executable, args...)
	cmd.Dir, cmd.Env = root, append([]string{}, command.Env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, output, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Geteuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getegid(), Size: 1}}, GidMappingsEnableSetgroups: false,
		UseCgroupFD: true, CgroupFD: int(file.Fd())}
	if err = cmd.Start(); err != nil {
		file.Close()
		os.Remove(group)
		return nil, err
	}
	n.command = cmd
	return n, nil
}

// 只复制当前宿主 ELF 明确依赖的公开系统库，避免 chroot 后缺动态加载器。
// 不发现客户端、账号或配置；缺少白名单库时不退回宿主文件系统。
func copyLinuxRuntime(root, executable string) error {
	file, err := elf.Open(executable)
	if err != nil {
		return err
	}
	defer file.Close()
	paths := []string{}
	for _, program := range file.Progs {
		if program.Type == elf.PT_INTERP {
			data := make([]byte, program.Filesz)
			if _, err = program.ReadAt(data, 0); err != nil {
				return err
			}
			paths = append(paths, strings.TrimRight(string(data), "\x00"))
		}
	}
	imports, err := file.ImportedLibraries()
	if err != nil {
		return err
	}
	for _, library := range imports {
		if filepath.Base(library) != library {
			return protocol.ErrDenied
		}
		found := false
		for _, dir := range []string{"/lib/x86_64-linux-gnu", "/usr/lib/x86_64-linux-gnu", "/lib64", "/usr/lib64"} {
			path := filepath.Join(dir, library)
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				paths = append(paths, path)
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("当前 ELF 的公开运行库不可用: %s", library)
		}
	}
	for _, path := range paths {
		if !strings.HasPrefix(path, "/lib/") && !strings.HasPrefix(path, "/lib64/") && !strings.HasPrefix(path, "/usr/lib/") && !strings.HasPrefix(path, "/usr/lib64/") {
			return protocol.ErrDenied
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		target := filepath.Join(root, strings.TrimPrefix(path, "/"))
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		if err = os.WriteFile(target, data, 0500); err != nil {
			return err
		}
	}
	return nil
}

func processChild(args []string) (bool, error) {
	if len(args) < 1 || args[0] != processChildFlag {
		return false, nil
	}
	if len(args) < 2 || os.Getpid() != 1 || !filepath.IsAbs(args[1]) || !strings.HasPrefix(filepath.Base(args[1]), "tree-") {
		return true, protocol.ErrDenied
	}
	root := args[1]
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return true, err
	}
	if err := syscall.Mount("proc", filepath.Join(root, "proc"), "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
		return true, err
	}
	if err := syscall.Chroot(root); err != nil {
		return true, err
	}
	if err := syscall.Chdir("/work"); err != nil {
		return true, err
	}
	// PID 1 留作受信收尸器；业务父进程先退出时不能隐式杀死仍在运行的后代。
	cmd := exec.Command("/bin/"+executableName, args[2:]...)
	cmd.Env, cmd.Dir = append([]string{}, os.Environ()...), "/work"
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	born := time.Now()
	if err := cmd.Start(); err != nil {
		return true, err
	}
	waitErr := cmd.Wait()
	var exit *exec.ExitError
	if cmd.ProcessState == nil || waitErr != nil && !errors.As(waitErr, &exit) {
		return true, protocol.ErrUnknown
	}
	code := cmd.ProcessState.ExitCode()
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		return true, protocol.ErrUnknown
	}
	// 原业务父的 Wait 与 PID 1、全 cgroup 退出分开；后代仍活时保留收尸器。
	parent := ProcessEvent{Kind: "parent-exit", PID: cmd.Process.Pid, ExitCode: code,
		WallNS: time.Now().UnixNano(), MonoNS: int64(time.Since(born)),
		Detail: fmt.Sprintf("raw=%d exited=%t exit=%d signaled=%t signal=%d", uint32(status), status.Exited(), status.ExitStatus(), status.Signaled(), int(status.Signal()))}
	if err := json.NewEncoder(os.Stdout).Encode(parent); err != nil {
		return true, err
	}
	for {
		var status syscall.WaitStatus
		_, err := syscall.Wait4(-1, &status, 0, nil)
		if err == syscall.ECHILD {
			break
		}
		if err != nil && err != syscall.EINTR {
			return true, err
		}
	}
	if code < 0 {
		code = 125
	}
	os.Exit(code)
	return true, nil
}

func (n *nativeTree) pid() int {
	if n.command.Process == nil {
		return 0
	}
	return n.command.Process.Pid
}
func (n *nativeTree) childExitCodes() []int { return nil }

func (n *nativeTree) verify() error {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		all := true
		for _, namespace := range []string{"user", "mnt", "pid", "net"} {
			self, err := os.Readlink("/proc/self/ns/" + namespace)
			child, other := os.Readlink(fmt.Sprintf("/proc/%d/ns/%s", n.pid(), namespace))
			if err != nil || other != nil || self == child {
				all = false
				break
			}
		}
		if all {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return protocol.ErrDenied
}

func (n *nativeTree) members() (int, error) {
	var current syscall.Stat_t
	if err := syscall.Stat(n.cgroup, &current); err != nil {
		return -1, err
	}
	if current.Dev != n.stat.Dev || current.Ino != n.stat.Ino {
		return -1, protocol.ErrDenied
	}
	data, err := os.ReadFile(filepath.Join(n.cgroup, "cgroup.procs"))
	if err != nil {
		return -1, err
	}
	entries, err := os.ReadDir(n.cgroup)
	if err != nil {
		return -1, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return -1, protocol.ErrDenied
		}
	}
	for _, pid := range strings.Fields(string(data)) {
		if _, err := strconv.Atoi(pid); err != nil {
			return -1, err
		}
	}
	return len(strings.Fields(string(data))), nil
}

func (n *nativeTree) kill() error {
	if _, err := n.members(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(n.cgroup, "cgroup.kill"), []byte("1"), 0600)
}

func (n *nativeTree) wait(_ func(int, string)) (int, error) {
	err := n.command.Wait()
	if n.command.ProcessState == nil {
		return -1, protocol.ErrUnknown
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return n.command.ProcessState.ExitCode(), err
	}
	// 非零退出和信号退出均有原生 ProcessState；它们是已取证的结果。
	return n.command.ProcessState.ExitCode(), nil
}

func (n *nativeTree) waitDetail() string {
	status, ok := n.command.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		return ""
	}
	return fmt.Sprintf("raw=%d exited=%t exit=%d signaled=%t signal=%d", uint32(status), status.Exited(), status.ExitStatus(), status.Signaled(), int(status.Signal()))
}

func (n *nativeTree) close() error {
	if err := n.file.Close(); err != nil {
		return err
	}
	return os.Remove(n.cgroup)
}
