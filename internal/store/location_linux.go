package store

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func localDisk(dir string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return err
	}
	switch st.Type {
	case unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC:
		return nil
	}
	return errLocation // 网络、用户态挂载和未知文件系统均不放行
}

func linked(info os.FileInfo) bool { return info.Mode()&os.ModeSymlink != 0 }

func privateFile(_ string, info os.FileInfo) bool {
	st := info.Sys().(*syscall.Stat_t)
	return st.Uid == uint32(os.Geteuid()) && st.Nlink == 1 && info.Mode().Perm()&0077 == 0
}

func privateDir(dir string) error {
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errLocation
	}
	return nil
}

func tryLock(f *os.File) error {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return ErrActive
	}
	return err
}
