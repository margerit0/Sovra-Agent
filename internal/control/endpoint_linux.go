package control

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type localListener struct{ *net.UnixListener }

func localAddress(name string) (*net.UnixAddr, error) {
	dir := filepath.Dir(name)
	if !filepath.IsAbs(name) || filepath.Clean(name) != name || !label.MatchString(filepath.Base(name)) {
		return nil, ErrDenied
	}
	actual, err := filepath.EvalSymlinks(dir)
	if err != nil || actual != dir {
		return nil, ErrDenied
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, ErrDenied
	}
	return &net.UnixAddr{Name: name, Net: "unix"}, nil
}
func listenLocal(name string) (localListener, error) {
	a, err := localAddress(name)
	if err != nil {
		return localListener{}, err
	}
	l, err := net.ListenUnix("unix", a)
	return localListener{l}, err
}
func (l localListener) accept() (net.Conn, error) {
	if err := l.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}
	return l.AcceptUnix()
}
func dialLocal(name string) (net.Conn, error) {
	a, err := localAddress(name)
	if err != nil {
		return nil, err
	}
	return net.DialTimeout("unix", a.String(), timeout)
}
