package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Location 来自受信部署配置，父目录必须已存在。非标准项目、同步工具的
// 自定义根目录必须列入 ExcludedRoots；不从 Issue 或模型参数指定数据库路径。
type Location struct {
	Dir           string
	ExcludedRoots []string
}

var errLocation = errors.New("账本必须使用独占、受保护、非项目且不同步的本地目录")

func (l Location) acquire() (*os.File, error) {
	dir := l.Dir
	if !filepath.IsAbs(dir) || dir != filepath.Clean(dir) || dir == filepath.Dir(dir) || strings.HasPrefix(dir, `\\`) || strings.HasPrefix(dir, "//") {
		return nil, errLocation
	}
	if err := localDisk(filepath.Dir(dir)); err != nil {
		return nil, err
	}
	roots := append([]string{}, l.ExcludedRoots...)
	for _, name := range []string{"OneDrive", "OneDriveConsumer", "OneDriveCommercial"} {
		if root := os.Getenv(name); root != "" {
			roots = append(roots, root)
		}
	}
	for _, root := range roots {
		if !filepath.IsAbs(root) {
			return nil, errLocation
		}
		rel, err := filepath.Rel(root, dir)
		if err == nil && filepath.IsLocal(rel) {
			return nil, errLocation
		}
	}
	for p := dir; ; p = filepath.Dir(p) {
		name := strings.ToLower(filepath.Base(p))
		if name == ".git" || strings.HasPrefix(name, "onedrive") || name == "dropbox" || name == "icloud drive" || name == "iclouddrive" || name == "google drive" || name == "nextcloud" {
			return nil, errLocation
		}
		info, err := os.Lstat(p)
		if err == nil {
			if !info.IsDir() || linked(info) {
				return nil, errLocation
			}
			for _, marker := range []string{".git", ".stfolder", ".dropbox"} {
				if _, err = os.Lstat(filepath.Join(p, marker)); !errors.Is(err, os.ErrNotExist) {
					return nil, errLocation
				}
			}
		} else if p != dir || !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	if err := localDisk(dir); err != nil {
		return nil, err
	}
	for _, name := range []string{"engine.lock", ledger, ledger + "-wal", ledger + "-shm", ledger + "-journal"} {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || linked(info) || !privateFile(path, info) {
			return nil, errLocation
		}
	}
	lock, err := os.OpenFile(filepath.Join(dir, "engine.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = tryLock(lock); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}
