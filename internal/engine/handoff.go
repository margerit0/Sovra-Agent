package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/store"
)

var ErrHandoff = errors.New("交接资料、引用、计划或接收范围无效")

const (
	maxHandoffItems   = 256
	maxHandoffBytes   = 32 << 10
	maxHandoffSummary = 2048
)

var handoffAlias = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_:-]{0,127}$`)
var handoffSecret = regexp.MustCompile(`(?i)(sk-[a-zA-Z0-9_-]+|-----BEGIN [A-Z ]*PRIVATE KEY-----|(?:api[_-]?key|(?:access|refresh|session)[_-]?token)\s*[:=]|authorization\s*:\s*bearer)`)

func validHandoffRef(ref string) bool {
	return handoffAlias.MatchString(ref) && !handoffSecret.MatchString(ref)
}

// 片段必须在受信来源处完成分类；本层不读取或猜测任意日志的秘密。
type HandoffPart struct {
	Text      string
	Sensitive bool
}

func (*HandoffPart) UnmarshalJSON([]byte) error  { return ErrHandoff }
func (HandoffPart) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }
func (HandoffPart) Format(s fmt.State, _ rune)   { _, _ = io.WriteString(s, "engine.HandoffPart") }

// Proof 仅携带原执行端的结果摘要，不能凭其自报内容取得资料或执行许可。
type HandoffProof struct{ fact protocol.Fact }

func HandoffProofFor(f protocol.Fact) *HandoffProof { return &HandoffProof{fact: f} }
func (*HandoffProof) UnmarshalJSON([]byte) error    { return ErrHandoff }
func (HandoffProof) MarshalJSON() ([]byte, error)   { return []byte(`{}`), nil }
func (HandoffProof) Format(s fmt.State, _ rune)     { _, _ = io.WriteString(s, "engine.HandoffProof") }

type HandoffMaterial struct {
	Ref, WorkID, Kind, Origin, ProofRef string
	Instruction                         int64
	Summary, Content                    []HandoffPart
	Sources                             []string
	Proof                               *HandoffProof
}

func (*HandoffMaterial) UnmarshalJSON([]byte) error  { return ErrHandoff }
func (HandoffMaterial) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }
func (HandoffMaterial) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "engine.HandoffMaterial")
}

type HandoffAccess struct {
	Evidence EvidencePermit
	Target   store.HandoffTarget
	Routes   []provider.Route
}

func (*HandoffAccess) UnmarshalJSON([]byte) error { return ErrHandoff }

type handoffMaterial struct {
	material  HandoffMaterial
	available bool
	access    []HandoffAccess
}

// Catalog 是明确登记的有界投影。没有文件发现、默认许可或已披露正文缓存。
// 资料变更与当次同步接收共用此锁；不能在锁内进行网络或客户端 I/O。
type HandoffCatalog struct {
	mu        sync.RWMutex
	materials map[string]handoffMaterial
}

func (*HandoffCatalog) Format(s fmt.State, _ rune)   { _, _ = io.WriteString(s, "engine.HandoffCatalog") }
func (*HandoffCatalog) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }
func NewHandoffCatalog() *HandoffCatalog {
	return &HandoffCatalog{materials: map[string]handoffMaterial{}}
}

func publicHandoffText(parts []HandoffPart) string {
	var text strings.Builder
	for _, part := range parts {
		if !part.Sensitive {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

func validHandoffParts(parts []HandoffPart, limit int) bool {
	if len(parts) > 64 {
		return false
	}
	size := 0
	for _, p := range parts {
		if !utf8.ValidString(p.Text) || strings.ContainsRune(p.Text, 0) {
			return false
		}
		size += len(p.Text)
		if size > limit {
			return false
		}
	}
	return !handoffSecret.MatchString(publicHandoffText(parts))
}

func (c *HandoffCatalog) Put(ctx context.Context, m HandoffMaterial) error {
	if _, err := provider.ManagementActor(ctx); err != nil {
		return err
	}
	if c == nil || !validHandoffRef(m.Ref) || !validHandoffRef(m.WorkID) || !validHandoffRef(m.Origin) ||
		m.Instruction < 0 || m.ProofRef != "" && !validHandoffRef(m.ProofRef) || !validHandoffParts(m.Summary, maxHandoffSummary) || !validHandoffParts(m.Content, maxHandoffBytes) || len(m.Sources) > maxHandoffItems ||
		m.Kind == "evidence" && (len(m.Content) != 0 || len(m.Summary) != 0 || m.Proof != nil) ||
		!slices.Contains([]string{"evidence", "goal", "instruction", "decision", "progress", "change", "command", "result", "todo", "history"}, m.Kind) {
		return ErrHandoff
	}
	for _, ref := range m.Sources {
		if !validHandoffRef(ref) {
			return ErrHandoff
		}
	}
	if m.Proof != nil {
		encoded, err := json.Marshal(m.Proof.fact)
		if err != nil || len(encoded) > maxHandoffBytes {
			return ErrHandoff
		}
		proof := *m.Proof
		m.Proof = &proof
	}
	m.Summary, m.Content, m.Sources = slices.Clone(m.Summary), slices.Clone(m.Content), slices.Clone(m.Sources)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.materials == nil {
		c.materials = map[string]handoffMaterial{}
	}
	if _, ok := c.materials[m.Ref]; ok || len(c.materials) >= maxHandoffItems {
		return ErrHandoff
	}
	c.materials[m.Ref] = handoffMaterial{material: m, available: true}
	return nil
}

func validHandoffRoutes(routes []provider.Route) bool {
	if len(routes) == 0 || len(routes) > maxHandoffItems {
		return false
	}
	for _, r := range routes {
		if !validHandoffRef(r.Service) || !validHandoffRef(r.AccountRef) || !slices.Contains([]string{"subscription", "extra_paid", "metered"}, r.Billing) {
			return false
		}
	}
	return true
}

func validHandoffTarget(t store.HandoffTarget) bool {
	return validHandoffRef(t.WorkID) && validHandoffRef(t.RunnerID) && validHandoffRef(t.ProfileID) && t.BindingRevision > 0 && t.ProfileRevision > 0 &&
		(t.Role == "router" || t.Role == "worker") && (t.Client == "codex" || t.Client == "claude")
}

func (c *HandoffCatalog) SetAccess(ctx context.Context, ref string, access []HandoffAccess) error {
	if _, err := provider.ManagementActor(ctx); err != nil {
		return err
	}
	if c == nil || !validHandoffRef(ref) || len(access) > maxHandoffItems {
		return ErrHandoff
	}
	copy := slices.Clone(access)
	for i, a := range copy {
		if !validHandoffTarget(a.Target) || !validHandoffRoutes(a.Routes) {
			return ErrHandoff
		}
		copy[i].Routes = slices.Clone(a.Routes)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.materials[ref]
	if !ok {
		return ErrHandoff
	}
	for _, a := range copy {
		if a.Target.WorkID != m.material.WorkID {
			return ErrHandoff
		}
	}
	m.access = copy
	c.materials[ref] = m
	return nil
}

func (c *HandoffCatalog) SetAvailable(ctx context.Context, ref string, available bool) error {
	if _, err := provider.ManagementActor(ctx); err != nil {
		return err
	}
	if c == nil || !validHandoffRef(ref) {
		return ErrHandoff
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.materials[ref]
	if !ok {
		return ErrHandoff
	}
	m.available = available
	c.materials[ref] = m
	return nil
}

type HandoffStepInput struct {
	ID, Ref  string
	Requires []string
}
type HandoffPlan struct {
	Refs  []string
	Steps []HandoffStepInput
}
type HandoffRequest struct {
	Ref    store.WorkRef
	Target store.HandoffTarget
	Plan   HandoffPlan
}
type HandoffReference struct {
	Ref       store.WorkRef
	Target    store.HandoffTarget
	Reference string
}

func (*HandoffPlan) UnmarshalJSON([]byte) error      { return ErrHandoff }
func (*HandoffRequest) UnmarshalJSON([]byte) error   { return ErrHandoff }
func (*HandoffReference) UnmarshalJSON([]byte) error { return ErrHandoff }

type HandoffEntry struct {
	Ref, Source, Summary, State string
	Instruction                 int64
	Verified                    bool
}
type HandoffTool struct {
	CallID, State string
	Action        protocol.Action
	Instruction   int64
}
type HandoffStep struct {
	ID, Ref, Summary, State string
	MissingRefs             []string
}
type HandoffGap struct{ Ref, Code string }
type HandoffScope struct {
	Repository, File string
	Strength         domain.Strength
	Workspace        protocol.Workspace
	ExecutionAllowed bool
}
type Handoff struct {
	WorkID                                                    string
	Target                                                    store.HandoffTarget
	TicketID, PreviousRevision, Instruction, ProgressRevision int64
	Goal, LatestInstruction                                   *HandoffEntry
	Decisions, Progress, Changes, Commands, Results           []HandoffEntry
	Steps                                                     []HandoffStep
	Tools                                                     []HandoffTool
	Scope                                                     HandoffScope
	BindingState, PauseReason                                 string
	Refs                                                      []string
	Gaps                                                      []HandoffGap
}
type HandoffRecall struct {
	Ref, State, Summary, Content string
	Instruction                  int64
	Verified                     bool
	Refs                         []string
}
type HandoffEnvelope struct {
	Handoff *Handoff
	Recall  *HandoffRecall
}

func cloneHandoffEnvelope(e HandoffEnvelope) HandoffEnvelope {
	if e.Handoff != nil {
		h := *e.Handoff
		if h.Goal != nil {
			g := *h.Goal
			h.Goal = &g
		}
		if h.LatestInstruction != nil {
			i := *h.LatestInstruction
			h.LatestInstruction = &i
		}
		h.Decisions, h.Progress, h.Changes, h.Commands, h.Results = slices.Clone(h.Decisions), slices.Clone(h.Progress), slices.Clone(h.Changes), slices.Clone(h.Commands), slices.Clone(h.Results)
		h.Tools, h.Refs, h.Gaps = slices.Clone(h.Tools), slices.Clone(h.Refs), slices.Clone(h.Gaps)
		h.Steps = slices.Clone(h.Steps)
		for i := range h.Steps {
			h.Steps[i].MissingRefs = slices.Clone(h.Steps[i].MissingRefs)
		}
		e.Handoff = &h
	}
	if e.Recall != nil {
		r := *e.Recall
		r.Refs = slices.Clone(r.Refs)
		e.Recall = &r
	}
	return e
}

// 合成接收方只保存当次看到的结构。Last 是已披露事实的副本，不是召回或权限缓存。
// 没有回调、队列、客户端或网络发送；实际模型交付仍须单独经 T034。
type SyntheticHandoffReceiver struct {
	target store.HandoffTarget
	route  provider.Route
	mu     sync.Mutex
	count  int64
	last   HandoffEnvelope
}

func (*SyntheticHandoffReceiver) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "engine.SyntheticHandoffReceiver")
}
func NewSyntheticHandoffReceiver(t store.HandoffTarget, r provider.Route) *SyntheticHandoffReceiver {
	return &SyntheticHandoffReceiver{target: t, route: r}
}
func (r *SyntheticHandoffReceiver) Count() int64 { r.mu.Lock(); defer r.mu.Unlock(); return r.count }
func (r *SyntheticHandoffReceiver) Last() HandoffEnvelope {
	r.mu.Lock()
	defer r.mu.Unlock()
	return cloneHandoffEnvelope(r.last)
}
func (r *SyntheticHandoffReceiver) accept(e HandoffEnvelope) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = cloneHandoffEnvelope(e)
	r.count++
}

func normalizedHandoffPlan(p HandoffPlan) (HandoffPlan, error) {
	if len(p.Refs) > maxHandoffItems || len(p.Steps) > maxHandoffItems {
		return HandoffPlan{}, ErrHandoff
	}
	p.Refs = slices.Clone(p.Refs)
	p.Steps = slices.Clone(p.Steps)
	seen := map[string]bool{}
	for _, ref := range p.Refs {
		if !validHandoffRef(ref) || seen[ref] {
			return HandoffPlan{}, ErrHandoff
		}
		seen[ref] = true
	}
	seen = map[string]bool{}
	for i, s := range p.Steps {
		if !validHandoffRef(s.ID) || !validHandoffRef(s.Ref) || seen[s.ID] || len(s.Requires) > maxHandoffItems {
			return HandoffPlan{}, ErrHandoff
		}
		seen[s.ID] = true
		p.Steps[i].Requires = slices.Clone(s.Requires)
		for _, ref := range s.Requires {
			if !validHandoffRef(ref) {
				return HandoffPlan{}, ErrHandoff
			}
		}
	}
	return p, nil
}

func DeliverHandoff(ctx context.Context, s *store.Store, c *HandoffCatalog, in HandoffRequest, r *SyntheticHandoffReceiver) error {
	if s == nil || c == nil || r == nil || !validHandoffTarget(in.Target) {
		return ErrHandoff
	}
	p, err := normalizedHandoffPlan(in.Plan)
	if err != nil {
		return err
	}
	f, err := s.ReadHandoffFacts(ctx, in.Ref, in.Target)
	if err != nil {
		return err
	}
	return deliverHandoffFacts(ctx, s, c, in.Ref, f, p, "", r)
}
func RecallHandoff(ctx context.Context, s *store.Store, c *HandoffCatalog, in HandoffReference, r *SyntheticHandoffReceiver) error {
	if s == nil || c == nil || r == nil || !validHandoffTarget(in.Target) || !validHandoffRef(in.Reference) {
		return ErrHandoff
	}
	f, err := s.ReadHandoffFacts(ctx, in.Ref, in.Target)
	if err != nil {
		return err
	}
	return deliverHandoffFacts(ctx, s, c, in.Ref, f, HandoffPlan{}, in.Reference, r)
}

type handoffProjection struct {
	entry    HandoffEntry
	content  string
	refs     []string
	origin   store.HandoffOrigin
	readable bool
}
type handoffView struct {
	evidence bool
	facts    store.HandoffFacts
	catalog  *HandoffCatalog
	origins  map[string]store.HandoffOrigin
	memo     map[string]handoffProjection
	visiting map[string]bool
}

func (v *handoffView) project(ref string) handoffProjection {
	if p, ok := v.memo[ref]; ok {
		return p
	}
	if v.visiting[ref] || len(v.visiting) >= maxHandoffItems {
		return handoffProjection{}
	}
	v.visiting[ref] = true
	defer delete(v.visiting, ref)
	m, ok := v.catalog.materials[ref]
	if !ok || !m.available || m.material.Kind == "evidence" && !v.evidence || m.material.WorkID != v.facts.Work.ID {
		return handoffProjection{}
	}
	allowed := slices.ContainsFunc(m.access, func(a HandoffAccess) bool {
		return a.Target == v.facts.Target && !slices.ContainsFunc(v.facts.Routes, func(r provider.Route) bool { return !slices.Contains(a.Routes, r) })
	})
	if !allowed {
		return handoffProjection{}
	}
	data := m.material
	o, ok := v.origins[data.Origin]
	if !ok {
		return handoffProjection{}
	}
	state, valid := handoffMaterialState(data, o, v.facts)
	if !valid {
		return handoffProjection{}
	}
	for _, source := range data.Sources {
		p := v.project(source)
		if !p.readable || p.entry.State == "unverified" {
			return handoffProjection{}
		}
		if p.entry.State == "historical" && slices.Contains([]string{"progress", "change", "result"}, data.Kind) {
			state = "historical"
		}
	}
	p := handoffProjection{entry: HandoffEntry{Ref: ref, Source: o.Ref, Summary: publicHandoffText(data.Summary), State: state, Instruction: o.Instruction, Verified: state == "confirmed" && handoffVerified(data, o)}, content: publicHandoffText(data.Content), refs: slices.Clone(data.Sources), origin: o, readable: true}
	if data.Kind == "instruction" || data.Kind == "todo" {
		p.entry.Instruction = data.Instruction
	}
	if state == "unverified" {
		p.entry.Summary, p.content = "", ""
	}
	v.memo[ref] = p
	return p
}

func handoffMaterialState(m HandoffMaterial, o store.HandoffOrigin, f store.HandoffFacts) (string, bool) {
	switch m.Kind {
	case "goal":
		return "known", o.Kind == "trigger" && o.ID == fmt.Sprint(f.Work.TriggerID)
	case "instruction", "todo":
		if o.Kind != "trigger" || m.Instruction < 1 ||
			(o.ID == fmt.Sprint(f.Work.TriggerID) && m.Instruction != 1) ||
			(o.ID != fmt.Sprint(f.Work.TriggerID) && (m.Instruction < 2 || o.State != "received")) {
			return "", false
		}
		if m.Instruction != f.Instruction {
			return "historical", true
		}
		return "known", true
	case "decision":
		return "known", o.Kind == "trigger" || o.Kind == "report"
	case "history", "evidence":
		return "available", true
	case "progress", "change", "command", "result":
		if o.Kind != "call" && o.Kind != "report" || m.Kind == "change" && (o.Kind != "call" || o.Action != protocol.Edit) || m.Kind == "command" && o.Kind != "call" {
			return "", false
		}
		if !o.Confirmed || m.Instruction != 0 && m.Instruction != o.Instruction || m.Kind != "command" && (m.ProofRef == "" || m.ProofRef != o.ResultRef) {
			return "unverified", true
		}
		if o.Instruction != f.Instruction {
			return "historical", true
		}
		if m.Kind == "command" {
			return "completed", true
		}
		return "confirmed", true
	}
	return "", false
}

func handoffVerified(m HandoffMaterial, o store.HandoffOrigin) bool {
	if o.Kind == "report" {
		return o.State == "ready" && o.Verdict == "passed" && o.Version == o.Expected
	}
	if o.Kind != "call" || o.Action != protocol.Verify || m.Proof == nil {
		return false
	}
	f := m.Proof.fact
	return f.Call.CallID == o.ID && f.Call.Instruction == o.Instruction && f.Call.Operation.Action == o.Action &&
		f.Call.Fingerprint() == o.Fingerprint && f.Ref() == o.ResultRef && f.Verdict == "passed" && f.Version == o.Expected
}

func (v *handoffView) build(p HandoffPlan) *Handoff {
	f := v.facts
	h := &Handoff{WorkID: f.Work.ID, Target: f.Target, TicketID: f.Work.TicketID, PreviousRevision: f.PreviousRevision, Instruction: f.Instruction, ProgressRevision: f.ProgressRevision, BindingState: f.BindingState, PauseReason: f.PauseReason}
	var goals, instructions []HandoffEntry
	for _, ref := range p.Refs {
		projection := v.project(ref)
		if !projection.readable {
			h.Gaps = append(h.Gaps, HandoffGap{ref, "unavailable"})
			continue
		}
		m := v.catalog.materials[ref].material
		e := projection.entry
		if m.Kind == "instruction" && e.State == "historical" {
			continue
		}
		h.Refs = append(h.Refs, ref)
		if o := projection.origin; o.Kind == "call" && !slices.ContainsFunc(h.Tools, func(t HandoffTool) bool { return t.CallID == o.ID }) {
			h.Tools = append(h.Tools, HandoffTool{CallID: o.ID, State: o.State, Action: o.Action, Instruction: o.Instruction})
		}
		if e.State == "unverified" || e.State == "historical" {
			h.Gaps = append(h.Gaps, HandoffGap{ref, e.State})
			continue
		}
		if m.Kind != "history" && e.Summary == "" {
			h.Gaps = append(h.Gaps, HandoffGap{ref, "summary_missing"})
			continue
		}
		switch m.Kind {
		case "goal":
			goals = append(goals, e)
		case "instruction":
			instructions = append(instructions, e)
		case "decision":
			h.Decisions = append(h.Decisions, e)
		case "progress":
			h.Progress = append(h.Progress, e)
		case "change":
			h.Changes = append(h.Changes, e)
		case "command":
			h.Commands = append(h.Commands, e)
		case "result":
			h.Results = append(h.Results, e)
		}
	}
	if len(goals) == 1 {
		h.Goal = &goals[0]
		h.Scope = HandoffScope{Repository: f.Repository, File: f.Scope, Strength: f.Strength, Workspace: f.Workspace}
	} else {
		h.Gaps = append(h.Gaps, HandoffGap{"goal", "missing_or_ambiguous"})
	}
	if len(instructions) == 1 {
		h.LatestInstruction = &instructions[0]
	} else {
		h.Gaps = append(h.Gaps, HandoffGap{"instruction", "missing_or_ambiguous"})
	}
	for _, s := range p.Steps {
		own := v.project(s.Ref)
		if !own.readable {
			continue
		}
		step := HandoffStep{ID: s.ID, Ref: s.Ref, Summary: own.entry.Summary, State: "available"}
		if own.entry.State == "historical" || own.entry.State == "unverified" {
			step.MissingRefs = append(step.MissingRefs, s.Ref)
		}
		for _, ref := range s.Requires {
			e := v.project(ref)
			if !e.readable || e.entry.State == "unverified" || e.entry.State == "historical" {
				step.MissingRefs = append(step.MissingRefs, ref)
			}
		}
		if len(step.MissingRefs) != 0 {
			step.State = "blocked"
		}
		h.Steps = append(h.Steps, step)
	}
	return h
}

func deliverHandoffFacts(ctx context.Context, s *store.Store, c *HandoffCatalog, ref store.WorkRef, f store.HandoffFacts, p HandoffPlan, recall string, r *SyntheticHandoffReceiver) error {
	if r.target != f.Target || !validHandoffRoutes(f.Routes) || !slices.Contains(f.Routes, r.route) {
		return ErrHandoff
	}
	// 当次来源与许可一直保持到接收完成，缓存只持内容不能越过此检查。
	c.mu.RLock()
	defer c.mu.RUnlock()
	v := handoffView{facts: f, catalog: c, origins: map[string]store.HandoffOrigin{}, memo: map[string]handoffProjection{}, visiting: map[string]bool{}}
	for _, origin := range f.Origins {
		v.origins[origin.Ref] = origin
	}
	var envelope HandoffEnvelope
	if recall == "" {
		envelope.Handoff = v.build(p)
	} else {
		projection := v.project(recall)
		result := HandoffRecall{Ref: recall, State: "unavailable"}
		if projection.readable {
			result.State, result.Summary, result.Content = projection.entry.State, projection.entry.Summary, projection.content
			result.Instruction, result.Verified, result.Refs = projection.entry.Instruction, projection.entry.Verified, projection.refs
		}
		envelope.Recall = &result
	}
	encoded, err := json.Marshal(envelope)
	if err != nil || len(encoded) > maxHandoffBytes {
		return ErrHandoff
	}
	return s.CheckHandoffFacts(ctx, ref, f, func() { r.accept(envelope) })
}
