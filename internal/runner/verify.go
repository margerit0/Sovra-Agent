package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrChanged = errors.New("工作区、基准或预期内容不匹配")
var filename = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,100}\.json$`)

const maxFile = 64 << 10

func Digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// Check 由可信项目配置指定，不能由编辑建议、验证声明或自由命令指定。
type Check struct{ Key, Want string }

func (g Check) Target() string { b, _ := json.Marshal(g); return Digest(b) }

// 只接受无重复键的平坦字符串配置，保留其余字段、顺序及空白字节。
func (g Check) field(data []byte) (string, int, int, error) {
	if len(data) > maxFile || !utf8.Valid(data) || !json.Valid(data) {
		return "", 0, 0, ErrChanged
	}
	d := json.NewDecoder(bytes.NewReader(data))
	token, _ := d.Token()
	if token != json.Delim('{') {
		return "", 0, 0, ErrChanged
	}
	seen := map[string]bool{}
	var value string
	var start, end int
	for d.More() {
		key, _ := d.Token()
		k, ok := key.(string)
		if !ok || seen[k] {
			return "", 0, 0, ErrChanged
		}
		seen[k] = true
		offset := int(d.InputOffset())
		v, err := d.Token()
		s, ok := v.(string)
		if err != nil || !ok {
			return "", 0, 0, ErrChanged
		}
		if k == g.Key {
			value = s
			end = int(d.InputOffset())
			start = offset + bytes.IndexByte(data[offset:end], '"')
		}
	}
	if !seen[g.Key] {
		return "", 0, 0, ErrChanged
	}
	return value, start, end, nil
}
func (g Check) replace(data []byte, value string) ([]byte, error) {
	_, start, end, err := g.field(data)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(value)
	out := bytes.Join([][]byte{data[:start], b, data[end:]}, nil)
	if len(out) > maxFile {
		return nil, ErrChanged
	}
	return out, nil
}

// 只运行固定 Git 子命令，不继承用户凭据、代理、外部差异程序或全局配置。
func git(ctx context.Context, dir string, diff bool, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ALLOW_PROTOCOL=", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir)}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	out, err := io.ReadAll(io.LimitReader(stdout, 4*maxFile+1))
	if err != nil || len(out) > 4*maxFile {
		cancel()
	}
	exit := cmd.Wait()
	var status *exec.ExitError
	if diff && errors.As(exit, &status) && status.ExitCode() == 1 {
		exit = nil
	}
	if exit != nil || err != nil || ctx.Err() != nil || len(out) == 0 || len(out) > 4*maxFile {
		return nil, ErrChanged
	}
	return out, nil
}

// 仅在私有临时目录对比授权字段在基准上的变化，不从用户索引或整个工作树导出差异。
func (w *Workspace) patch(ctx context.Context, base []byte) ([]byte, error) {
	fixed, err := w.check.replace(base, w.check.Want)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "sovra-diff-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(dir)
	for _, item := range []struct {
		name string
		data []byte
	}{{"a", base}, {"b", fixed}} {
		sub := filepath.Join(dir, item.name)
		if err = os.Mkdir(sub, 0700); err != nil {
			return nil, err
		}
		defer os.Remove(sub)
		file := filepath.Join(sub, w.ref.Scope)
		defer os.Remove(file)
		if err = os.WriteFile(file, item.data, 0600); err != nil {
			return nil, err
		}
	}
	diff, err := git(ctx, dir, true, "diff", "--no-index", "--no-ext-diff", "--no-textconv", "--no-prefix", "--", "a/"+w.ref.Scope, "b/"+w.ref.Scope)
	if err != nil || !strings.HasPrefix(string(diff), "diff --git a/"+w.ref.Scope+" b/"+w.ref.Scope+"\n") {
		return nil, ErrChanged
	}
	return diff, nil
}
