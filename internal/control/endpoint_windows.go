package control

import (
	"net"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type pipeAddress string

func (a pipeAddress) Network() string { return "pipe" }
func (a pipeAddress) String() string  { return string(a) }

type pipeFile = os.File
type pipeConn struct{ *pipeFile }

func (c pipeConn) File() (*os.File, error) { return c.pipeFile, nil }
func (c pipeConn) LocalAddr() net.Addr     { return pipeAddress(c.Name()) }
func (c pipeConn) RemoteAddr() net.Addr    { return c.LocalAddr() }

type localListener struct {
	mu     *sync.Mutex
	handle windows.Handle
	name   string
}

func (l *localListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handle == windows.InvalidHandle {
		return nil
	}
	h := l.handle
	l.handle = windows.InvalidHandle
	_ = windows.CancelIoEx(h, nil)
	return windows.CloseHandle(h)
}
func pipeName(name string) (*uint16, error) {
	if !label.MatchString(name) {
		return nil, ErrDenied
	}
	return windows.UTF16PtrFromString("\\\\.\\pipe\\sovra-" + name)
}

func listenLocal(name string) (localListener, error) {
	path, err := pipeName(name)
	if err != nil {
		return localListener{}, err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return localListener{}, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return localListener{}, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	h, err := windows.CreateNamedPipe(path, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE|windows.FILE_FLAG_OVERLAPPED,
		windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 65536, 65536, 0, &sa)
	return localListener{new(sync.Mutex), h, name}, err
}
func (l *localListener) accept() (net.Conn, error) {
	l.mu.Lock()
	h := l.handle
	l.mu.Unlock()
	if h == windows.InvalidHandle {
		return nil, ErrDenied
	}
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(event)
	ov := windows.Overlapped{HEvent: event}
	err = windows.ConnectNamedPipe(h, &ov)
	if err == windows.ERROR_IO_PENDING {
		status, waitErr := windows.WaitForSingleObject(event, uint32(timeout/time.Millisecond))
		var n uint32
		if waitErr != nil || status != windows.WAIT_OBJECT_0 {
			windows.CancelIoEx(h, &ov)
			windows.GetOverlappedResult(h, &ov, &n, true)
			return nil, ErrDenied
		}
		err = windows.GetOverlappedResult(h, &ov, &n, true)
	}
	if err != nil && err != windows.ERROR_PIPE_CONNECTED {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handle != h {
		return nil, ErrDenied
	}
	l.handle = windows.InvalidHandle
	return pipeConn{os.NewFile(uintptr(h), l.name)}, nil
}

func dialLocal(name string) (net.Conn, error) {
	path, err := pipeName(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		return nil, err
	}
	return pipeConn{os.NewFile(uintptr(h), name)}, nil
}
