package runner

import (
	"fmt"
	"os"
	"syscall"
)

func identity(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	st := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() && st.Nlink != 1 {
		return "", ErrChanged
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}
