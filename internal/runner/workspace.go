package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

type Workspace struct {
	writer *workspaceWriter
	dir    string
	ref    protocol.Workspace
	check  Check
	rule   string
}

func (w *Workspace) Ref() protocol.Workspace { return w.ref }

// 使用目录与 Git 元数据目录的设备/文件身份，不把路径或同一 HEAD 当作绑定。
func directoryID(dir string) (string, error) {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return "", ErrChanged
	}
	f, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return identity(f)
}
func inspect(ctx context.Context, dir string) (string, string, error) {
	root, err := directoryID(dir)
	if err != nil {
		return "", "", err
	}
	meta, err := directoryID(filepath.Join(dir, ".git"))
	if err != nil {
		return "", "", err
	}
	head, err := git(ctx, dir, false, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", "", err
	}
	return Digest([]byte(root + "/" + meta)), strings.TrimSpace(string(head)), nil
}

// Bind 仅接受部署方预先配置的隔离 Git 根目录和单个根级 JSON 文件。
func Bind(ctx context.Context, dir, repo, scope string, g Check) (*Workspace, error) {
	if !filepath.IsAbs(dir) || dir != filepath.Clean(dir) || !filename.MatchString(scope) || !filepath.IsLocal(scope) || repo == "" || g.Key == "" || g.Want == "" || !utf8.ValidString(g.Key) || !utf8.ValidString(g.Want) {
		return nil, protocol.ErrDenied
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return nil, ErrChanged
	}
	id, base, err := inspect(ctx, dir)
	if err != nil {
		return nil, err
	}
	return &Workspace{dir: dir, ref: protocol.Workspace{ID: id, Base: base, Scope: scope, Repository: repo, Target: g.Target()}, check: g}, nil
}

func (w *Workspace) snapshot(ctx context.Context, root *os.Root) ([]byte, string, os.FileMode, error) {
	id, head, err := inspect(ctx, w.dir)
	if err != nil || id != w.ref.ID || head != w.ref.Base {
		return nil, "", 0, ErrChanged
	}
	return w.snapshotFile(root)
}

func (w *Workspace) snapshotFile(root *os.Root) ([]byte, string, os.FileMode, error) {
	actual, err := root.Stat(".")
	if err != nil {
		return nil, "", 0, err
	}
	bound, err := os.Stat(w.dir)
	if err != nil || !os.SameFile(actual, bound) {
		return nil, "", 0, ErrChanged
	}
	st, err := root.Lstat(w.ref.Scope)
	if err != nil || !st.Mode().IsRegular() {
		return nil, "", 0, ErrChanged
	}
	f, err := root.Open(w.ref.Scope)
	if err != nil {
		return nil, "", 0, err
	}
	defer f.Close()
	file, err := identity(f)
	if err != nil {
		return nil, "", 0, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(opened, st) {
		return nil, "", 0, ErrChanged
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil || len(data) > maxFile {
		return nil, "", 0, ErrChanged
	}
	return data, file, st.Mode().Perm(), nil
}

func (w *Workspace) write(ctx context.Context, root *os.Root, old, next []byte, id, version string, mode os.FileMode, c protocol.Call) error {
	name := ".sovra-" + rand.Text()
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer root.Remove(name)
	_, err = f.Write(next)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	current, file, perm, err := w.snapshot(ctx, root)
	if err != nil || file != id || perm != mode || !bytes.Equal(current, old) || ctx.Err() != nil {
		return ErrChanged
	}
	if currentVersion, err := w.version(root, current); err != nil || currentVersion != version {
		return ErrChanged
	}
	if w.writer != nil {
		return w.writer.ledger.ReplaceWorkspace(ctx, c, func() error {
			// 排队取得写连接期间文件仍可能被人工改动。
			data, latest, modeNow, e := w.snapshotFile(root)
			if e != nil || latest != id || modeNow != mode || !bytes.Equal(data, old) {
				return ErrChanged
			}
			if v, e := w.version(root, data); e != nil || v != version || ctx.Err() != nil {
				return ErrChanged
			}
			return root.Rename(name, w.ref.Scope)
		})
	}
	return root.Rename(name, w.ref.Scope)
}

// Result 的摘要将工具事实与正文绑定；账本只保留摘要，不持久化读取的文件。
type Result struct {
	Call    protocol.Call
	Version string
	Verdict string
	Data    []byte
}

func (r Result) Fact() protocol.Fact {
	return protocol.Fact{Call: r.Call, Version: r.Version, Verdict: r.Verdict, DataDigest: Digest(r.Data)}
}

// CheckVersion 只核对版本，不重跑验证或导出内容。
func (w *Workspace) CheckVersion(ctx context.Context, version string) error {
	root, err := os.OpenRoot(w.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	data, _, _, err := w.snapshot(ctx, root)
	if err != nil {
		return err
	}
	current, err := w.version(root, data)
	if err != nil || current != version {
		return ErrChanged
	}
	return nil
}

type LocalExecutor interface {
	Execute(context.Context, protocol.Receipt, func() (string, error)) error
}

func (w *Workspace) Run(ctx context.Context, worker LocalExecutor, r protocol.Receipt, value string) (Result, error) {
	c := r.Call
	op := c.Operation
	if c.Workspace != w.ref || !c.Allows(op) || !utf8.ValidString(value) || len(value) > 4096 ||
		(op.Action == protocol.Edit && (value == "" || op.Parameter != Digest([]byte(value)))) || (op.Action != protocol.Edit && value != "") {
		return Result{}, protocol.ErrDenied
	}
	var action store.WorkspaceAction
	if w.writer != nil {
		action.Binding = w.writer.binding
		ctx = store.WithWorkspaceAction(ctx, &action)
	}
	result := Result{Call: c}
	err := worker.Execute(ctx, r, func() (string, error) {
		root, err := os.OpenRoot(w.dir)
		if err != nil {
			return "", err
		}
		defer root.Close()
		data, file, perm, err := w.snapshot(ctx, root)
		if err != nil {
			return "", err
		}
		result.Version, err = w.version(root, data)
		if err != nil {
			return "", err
		}
		if op.Expected != result.Version && !(op.Action == protocol.Read && op.Expected == w.ref.Base) {
			return "", ErrChanged
		}
		got, _, _, err := w.check.field(data)
		if err != nil {
			return "", err
		}
		var base []byte
		if op.Action == protocol.Edit || op.Action == protocol.Patch {
			base, err = git(ctx, w.dir, false, "cat-file", "blob", w.ref.Base+":"+w.ref.Scope)
			if err != nil {
				return "", err
			}
		}
		switch op.Action {
		case protocol.Read:
			result.Data = data
		case protocol.Verify:
			result.Verdict = "failed"
			if got == w.check.Want {
				result.Verdict = "passed"
			}
		case protocol.Edit:
			original, _, _, err := w.check.field(base)
			if err != nil || got != original || got == value {
				return "", ErrChanged
			}
			next, err := w.check.replace(data, value)
			if err != nil {
				return "", err
			}
			if err = w.write(ctx, root, data, next, file, result.Version, perm, c); err != nil {
				return "", err
			}
			result.Version, err = w.version(root, next)
			if err != nil {
				return "", err
			}
			if w.writer != nil {
				action.Next, err = w.Baseline(ctx)
				if err != nil || !strings.HasSuffix(action.Next, "."+result.Version) {
					return "", ErrChanged
				}
			}
		case protocol.Patch:
			if got != w.check.Want {
				return "", ErrChanged
			}
			result.Data, err = w.patch(ctx, base)
			if err != nil {
				return "", err
			}
		default:
			return "", protocol.ErrDenied
		}
		return result.Fact().Ref(), nil
	})
	if err != nil {
		return Result{}, err
	}
	return result, nil
}
