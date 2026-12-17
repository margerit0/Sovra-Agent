package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// LocalJournal 在原设备的私有目录独立存事实，不能创建工单或授予执行权。
type LocalJournal struct {
	mu               sync.Mutex
	root             SessionRoot
	lock             *os.File
	device, instance string
	running          map[string]bool
}
type journalRecord struct {
	Version     int
	Fingerprint string
	Local       store.LocalFact
}
type journalControl struct {
	Device, Ref, Phase, Mandate, Pause, InstructionText                    string
	Generation, Ticket, Epoch, Instruction, ControlRevision, InputPosition int64
	Global                                                                 bool
}

func journalName(c protocol.Call) string {
	b, _ := json.Marshal([]any{c.TicketID, c.Operation.ID})
	return "receipt-" + protocol.Digest(b) + ".json"
}
func OpenLocalJournal(path, device string) (*LocalJournal, error) {
	if !protocol.ValidRef(device) {
		return nil, protocol.ErrDenied
	}
	root, err := AllowSessionRoot(path)
	if err != nil {
		return nil, err
	}
	lock, err := root.exclusive("journal")
	if err != nil {
		return nil, err
	}
	return &LocalJournal{root: root, lock: lock, device: device, instance: rand.Text(), running: map[string]bool{}}, nil
}
func (j *LocalJournal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.lock == nil {
		return nil
	}
	if len(j.running) != 0 {
		return protocol.ErrUnknown
	}
	err := j.lock.Close()
	j.lock = nil
	return err
}
func (j *LocalJournal) write(name string, value any) error {
	if j.lock == nil || j.root.check() != nil {
		return ErrSessionDirectory
	}
	root, err := os.OpenRoot(j.root.path)
	if err != nil {
		return err
	}
	defer root.Close()
	data, err := json.Marshal(value)
	if err != nil || len(data) > MaxSessionFrameBytes {
		return protocol.ErrDenied
	}
	tmp := "journal-" + rand.Text() + ".tmp"
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	return root.Rename(tmp, name)
}
func (j *LocalJournal) read(name string, value any) error {
	if j.lock == nil || j.root.check() != nil {
		return ErrSessionDirectory
	}
	root, err := os.OpenRoot(j.root.path)
	if err != nil {
		return err
	}
	defer root.Close()
	st, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > MaxSessionFrameBytes {
		return protocol.ErrUnknown
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxSessionFrameBytes+1))
	if err != nil || len(data) > MaxSessionFrameBytes {
		return protocol.ErrUnknown
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err = d.Decode(value); err != nil {
		return protocol.ErrUnknown
	}
	if err = d.Decode(new(any)); err != io.EOF {
		return protocol.ErrUnknown
	}
	return nil
}
func (j *LocalJournal) lookup(c protocol.Call) (store.LocalFact, error) {
	missing := store.LocalFact{Device: j.device, Call: c, State: "missing"}
	var saved journalRecord
	err := j.read(journalName(c), &saved)
	if errors.Is(err, os.ErrNotExist) {
		return missing, nil
	}
	if err != nil {
		missing.State = "unknown"
		return missing, err
	}
	fp := saved.Local.Call.Fingerprint()
	if saved.Version != 1 || saved.Local.Device != j.device || saved.Fingerprint != fmt.Sprintf("%x", fp) {
		missing.State = "unknown"
		return missing, protocol.ErrUnknown
	}
	if saved.Local.Call != c {
		return saved.Local, protocol.ErrConflict
	}
	if saved.Local.State == "running" && !j.running[c.CallID] {
		saved.Local.State = "unknown"
	}
	return saved.Local, nil
}
func (j *LocalJournal) Lookup(ctx context.Context, c protocol.Call) (store.LocalFact, error) {
	if ctx.Err() != nil {
		return store.LocalFact{}, ctx.Err()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.lookup(c)
}
func (j *LocalJournal) save(local store.LocalFact) error {
	fp := local.Call.Fingerprint()
	return j.write(journalName(local.Call), journalRecord{1, fmt.Sprintf("%x", fp), local})
}
func (j *LocalJournal) Record(ctx context.Context, c protocol.Call) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if c.TicketID <= 0 || c.CallID == "" || !c.Allows(c.Operation) {
		return protocol.ErrDenied
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	local, err := j.lookup(c)
	if err != nil {
		return err
	}
	if local.State != "missing" {
		if local.State == "unknown" {
			return protocol.ErrUnknown
		}
		return nil
	}
	local.State = "recorded"
	return j.save(local)
}
func (j *LocalJournal) begin(c protocol.Call) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	local, err := j.lookup(c)
	if err != nil {
		return err
	}
	if local.State == "completed" {
		return protocol.ErrConsumed
	}
	if local.State != "recorded" {
		return protocol.ErrUnknown
	}
	local.State, local.Ownership = "running", j.instance+":"+c.CallID
	if err = j.save(local); err != nil {
		return err
	}
	j.running[c.CallID] = true
	return nil
}

// 只记受信原工具的事实，不启动或重发工具。
func (j *LocalJournal) MarkStarted(ctx context.Context, c protocol.Call) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return j.begin(c)
}
func (j *LocalJournal) MarkFinished(ctx context.Context, fact protocol.Fact) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return j.finish(fact.Call, fact, true, nil)
}
func (j *LocalJournal) finish(c protocol.Call, fact protocol.Fact, called bool, runErr error) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	local, err := j.lookup(c)
	if err != nil {
		return err
	}
	defer delete(j.running, c.CallID)
	if runErr == nil {
		local.State, local.Fact = "completed", fact
	} else if !called {
		local.State, local.Ownership = "recorded", ""
	} else {
		local.State = "unknown"
	}
	return j.save(local)
}

// 先持久登记最新控制和指令，再查询原操作。控制快照本身没有业务启动权。
func (j *LocalJournal) SyncControl(ctx context.Context, p store.RemoteControl) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if p.Device != j.device || p.Generation <= 0 || p.Ticket <= 0 {
		return protocol.ErrDenied
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	name := "control-" + strconv.FormatInt(p.Ticket, 10) + ".json"
	var old journalControl
	err := j.read(name, &old)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && (old.Device != j.device || old.Generation > p.Generation || old.Generation == p.Generation && (old.Epoch > p.Epoch || old.Instruction > p.Instruction || old.ControlRevision > p.ControlRevision)) {
		return protocol.ErrDenied
	}
	return j.write(name, journalControl{Device: p.Device, Ref: p.Ref(), Generation: p.Generation, Ticket: p.Ticket, Epoch: p.Epoch, Instruction: p.Instruction, ControlRevision: p.ControlRevision,
		InputPosition: p.InputPosition, Phase: p.Phase, Mandate: p.Mandate, Pause: p.Pause, InstructionText: p.InstructionText, Global: p.Global})
}
func (j *LocalJournal) control(p store.RemoteControl) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	var saved journalControl
	if err := j.read("control-"+strconv.FormatInt(p.Ticket, 10)+".json", &saved); err != nil {
		return protocol.ErrUnknown
	}
	if saved.Device != p.Device || saved.Ref != p.Ref() {
		return protocol.ErrUnknown
	}
	return nil
}
func ReconcileDevice(ctx context.Context, j *LocalJournal, p store.RemoteControl) ([]store.LocalFact, error) {
	if j == nil || j.control(p) != nil {
		return nil, protocol.ErrUnknown
	}
	var facts []store.LocalFact
	for _, original := range p.Calls {
		local, err := j.Lookup(ctx, original.Call)
		if err != nil && !errors.Is(err, protocol.ErrConflict) {
			local = store.LocalFact{Device: p.Device, Call: original.Call, State: "unknown"}
		}
		facts = append(facts, local)
	}
	return facts, nil
}
