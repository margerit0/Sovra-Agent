package runner

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"sovra/internal/protocol"
)

// WithRule 仅供受信项目配置在首派前指定另获只读许可的根级规则。
// 同名字段必须与本次意图相符，不能由工具消息临时指定或删除依赖。
func (w *Workspace) WithRule(name string) (*Workspace, error) {
	if w.rule != "" || !filename.MatchString(name) || !filepath.IsLocal(name) || strings.EqualFold(name, w.ref.Scope) {
		return nil, protocol.ErrDenied
	}
	next := *w
	next.rule = name
	next.ref.Target = Digest([]byte(w.ref.Target + ":" + name))
	return &next, nil
}

type Proof struct{ Ref, Baseline, Target string }
type Review struct {
	PauseID, BaselineRef, CurrentRef, IntentRef, Impact string
	Version                                             string
	ProofRefs, History                                  []string
}

// 版本同时约束写目标和只读依赖。无依赖时沿用原证据格式。
func (w *Workspace) version(root *os.Root, data []byte) (string, error) {
	if w.rule == "" {
		return Digest(data), nil
	}
	st, err := root.Lstat(w.rule)
	if err != nil || !st.Mode().IsRegular() {
		return "", ErrChanged
	}
	f, err := root.Open(w.rule)
	if err != nil {
		return "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return "", ErrChanged
	}
	rule, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return "", err
	}
	version := Digest([]byte(Digest(data) + Digest(rule)))
	got, _, _, err := w.check.field(rule)
	if err != nil {
		return version, ErrChanged
	}
	if got != w.check.Want {
		return version, protocol.ErrConflict
	}
	return version, nil
}

// 各分量分别证明绑定、目标字段、完整工作版本。账本不保留文件正文。
func (w *Workspace) Baseline(ctx context.Context) (string, error) {
	root, err := os.OpenRoot(w.dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	data, _, _, err := w.snapshot(ctx, root)
	if err != nil {
		return "", err
	}
	field, _, _, err := w.check.field(data)
	if err != nil {
		return "", err
	}
	ref, _ := json.Marshal(w.ref)
	v, err := w.version(root, data)
	return Digest(ref) + "." + Digest([]byte(field)) + "." + v, err
}

func (w *Workspace) Review(ctx context.Context, pause, base, intent string, proofs []Proof) Review {
	r := Review{PauseID: pause, BaselineRef: base, IntentRef: intent, Impact: "unknown"}
	current, err := w.Baseline(ctx)
	r.CurrentRef = current
	old, now := strings.Split(base, "."), strings.Split(current, ".")
	switch {
	case pause == "" || len(old) != 3 || len(now) != 3 || old[0] != now[0] || len(old[2]) != 64:
	case err == protocol.ErrConflict || old[1] != now[1] || intent != w.ref.Target:
		r.Impact = "conflict"
	case err == nil:
		r.Impact = "independent"
		r.Version = now[2]
	}
	for _, p := range proofs {
		if r.Impact == "independent" && p.Ref != "" && p.Baseline == current && p.Target == intent {
			r.ProofRefs = append(r.ProofRefs, p.Ref)
		} else {
			r.History = append(r.History, p.Ref)
		}
	}
	return r
}
