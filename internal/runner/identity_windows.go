package runner

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
)

func identity(f *os.File) (string, error) {
	var st windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &st); err != nil {
		return "", err
	}
	if st.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || st.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 && st.NumberOfLinks != 1 {
		return "", ErrChanged
	}
	return fmt.Sprintf("%d:%d:%d", st.VolumeSerialNumber, st.FileIndexHigh, st.FileIndexLow), nil
}
