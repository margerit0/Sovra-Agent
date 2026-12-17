package engine

import (
	"context"
	"net"

	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type Reconnected struct {
	Control       store.RemoteControl
	State, Reason string
	Facts         []store.LocalFact
}

// Reconnect 不切回角色、不恢复暂停，也不重发工具。网络及设备查询在写事务外。
func (d Deployment) Reconnect(ctx context.Context, connection net.Conn, ticket int64, journal *runner.LocalJournal) (Reconnected, error) {
	var out Reconnected
	if !d.Cloud || d.Ledger == nil || journal == nil {
		return out, protocol.ErrDenied
	}
	p, err := d.Ledger.CaptureRemote(ctx, connection, ticket)
	if err != nil {
		return out, err
	}
	out.Control = p
	if err = journal.SyncControl(ctx, p); err != nil {
		return out, err
	}
	if err = d.Ledger.MarkRemoteSynced(ctx, p); err != nil {
		return out, err
	}
	out.Facts, err = runner.ReconcileDevice(ctx, journal, p)
	if err != nil {
		return out, err
	}
	for _, fact := range out.Facts {
		if err = d.Ledger.ReconcileRemote(ctx, p, fact); err != nil {
			return out, err
		}
	}
	out.State, err = d.Ledger.FinishRemoteSync(ctx, p)
	if out.State == "held" {
		out.Reason = "outcome_unknown"
	} else if p.Mandate != "valid" || p.Phase == "stopped" {
		out.Reason = "stopped"
	} else if p.Pause != "" || p.Global {
		out.Reason = "paused"
	}
	return out, err
}
