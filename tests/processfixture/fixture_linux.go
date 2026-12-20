package processfixture

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"time"

	"golang.org/x/sys/unix"
)

func counterNS() (int64, error) {
	var timestamp unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &timestamp)
	return timestamp.Nano(), err
}

func ConfigureCommand(*exec.Cmd) {}

func spawnDescendant(executable string) (int, error) {
	cmd := exec.Command(executable)
	cmd.Env = []string{"SOVRA_T026_PROCESS_MODE=orphan", "PATH="}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	return cmd.Process.Pid, nil
}

func parentDenied(pid int) bool {
	_, err := os.Open(fmt.Sprintf("/proc/%d/mem", pid))
	return err != nil
}

func transportDenied(name string) bool {
	conn, err := net.DialTimeout("unix", name, time.Second)
	if err == nil {
		conn.Close()
	}
	return err != nil
}
