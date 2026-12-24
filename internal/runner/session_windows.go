package runner

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func sessionLocalDisk(dir string) bool {
	root, err := windows.UTF16PtrFromString(filepath.VolumeName(dir) + `\`)
	return err == nil && windows.GetDriveType(root) == windows.DRIVE_FIXED
}

func sessionPrivateDir(dir string) error {
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return ErrSessionDirectory
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return ErrSessionDirectory
	}
	sid := user.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;OICI;FA;;;" + sid + ")")
	if err != nil {
		return ErrSessionDirectory
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err = windows.CreateDirectory(name, &sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return ErrSessionDirectory
	}
	if !sessionACL(dir, true) {
		return ErrSessionDirectory
	}
	return nil
}

func sessionACL(path string, dir bool) bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || !owner.Equals(user.User.Sid) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	if dir {
		ctrl, _, err := sd.Control()
		if err != nil || ctrl&windows.SE_DACL_PROTECTED == 0 {
			return false
		}
		if registered, valid := windowsLeasedACL(path, acl); registered {
			return valid
		}
	}
	if acl.AceCount != 1 {
		return false
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if windows.GetAce(acl, 0, &ace) != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
		return false
	}
	if dir {
		ctrl, _, err := sd.Control()
		if err != nil || ctrl&windows.SE_DACL_PROTECTED == 0 || ace.Header.AceFlags&windows.OBJECT_INHERIT_ACE == 0 {
			return false
		}
	}
	return (*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(user.User.Sid)
}

func sessionPrivateFile(path string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || !sessionACL(path, false) {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = identity(f)
	return err == nil
}

func lockSession(f *os.File) error {
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		return ErrSessionBusy
	}
	return nil
}
