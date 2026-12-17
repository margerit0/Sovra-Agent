package engine

import (
	"context"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// WaitDevice 在仍有独立步骤时只排入本机验证。最后一个独立步骤交回后再 ParkDevice。
func (d Deployment) WaitDevice(ctx context.Context, a protocol.Assignment, op protocol.Operation) (protocol.Call, error) {
	if !d.Cloud || d.Ledger == nil || a.Placement.Slot == "" {
		return protocol.Call{}, protocol.ErrDenied
	}
	return d.Ledger.QueueDevice(ctx, a, op)
}

func (d Deployment) ParkDevice(ctx context.Context, c protocol.Call) (protocol.Call, error) {
	if !d.Cloud || d.Ledger == nil {
		return protocol.Call{}, protocol.ErrDenied
	}
	if err := d.Ledger.ParkDevice(ctx, c); err != nil {
		return protocol.Call{}, err
	}
	c.Placement.Slot = ""
	return c, nil
}

type HistoricalFailure struct {
	Ticket                                         int64
	Version, Source, Excerpt, Failure, Explanation string
}

// 只从已获准的同一次失败取代码片段和日志。返回值没有当前验证通过这一状态。
func (d Deployment) ExplainFailure(ctx context.Context, a protocol.Assignment, catalog *HandoffCatalog, ref string) (HistoricalFailure, error) {
	var answer HistoricalFailure
	if !d.Cloud || d.Ledger == nil || catalog == nil {
		return answer, ErrHandoff
	}
	work := store.WorkRef{TicketID: a.TicketID}
	b, err := d.Ledger.Binding(ctx, work, "worker")
	if err != nil {
		return answer, err
	}
	f, err := d.Ledger.ReadHandoffFacts(ctx, work, store.HandoffTargetFor(b.Binding))
	if err != nil {
		return answer, err
	}
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	cloud := f
	cloud.Target.RunnerID = a.Placement.RunnerID
	v := handoffView{facts: cloud, catalog: catalog, origins: map[string]store.HandoffOrigin{}, memo: map[string]handoffProjection{}, visiting: map[string]bool{}}
	for _, o := range f.Origins {
		v.origins[o.Ref] = o
	}
	p := v.project(ref)
	m := catalog.materials[ref].material
	if !p.readable || m.Kind != "result" || m.Proof == nil || p.entry.Summary == "" || p.content == "" {
		return answer, ErrHandoff
	}
	proof := m.Proof.fact
	if proof.Verdict != "failed" || proof.Call.TicketID != a.TicketID || proof.Call.Workspace != a.Workspace || proof.Call.Operation.Action != protocol.Verify ||
		proof.Call.CallID != p.origin.ID || proof.Call.Fingerprint() != p.origin.Fingerprint || proof.Ref() != p.origin.ResultRef ||
		proof.Version != p.origin.Expected || !p.origin.Confirmed || proof.DataDigest != protocol.Digest([]byte(p.content)) {
		return answer, ErrHandoff
	}
	err = d.Ledger.CheckHistory(ctx, a, f, func() {
		answer = HistoricalFailure{Ticket: a.TicketID, Source: p.origin.Ref, Version: proof.Version, Excerpt: p.entry.Summary, Failure: p.content,
			Explanation: "历史验证失败，当前文件仍待原设备验证。"}
	})
	return answer, err
}
