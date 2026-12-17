package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/store"
)

// 只注册到 F03 同机人工通道。目录、设备描述和会话准备能力由宿主显式提供。
// 缺省不开监听器，不从设备身份、工单权限或请求正文推导维护者。
type ContinuityAdmin struct {
	Deployment engine.Deployment
	Maintainer string
	View       store.TicketView
	Devices    func(context.Context, string) (protocol.Device, bool)
	Local      func(context.Context, store.RoleKey, string) (store.RoleSite, error)
	Session    func(store.RoleKey) engine.SwitchBackSession
	Clock      func() (time.Time, bool)
}
type ContinuityPositionArgs struct{ Role, Position string }
type ContinuityGraceArgs struct{ Seconds int64 }
type ContinuityDaysArgs struct {
	Project string
	Days    int
}
type ContinuityDeviceArgs struct{ Device string }
type ContinuitySwitchArgs struct{ Ref, Device string }
type ContinuityStateArgs struct{ Kind, Subject string }

func (a ContinuityAdmin) Routes() map[string]Handler {
	m := map[string]Handler{}
	for _, name := range []string{"continuityPair", "continuityRevoke", "continuityPosition", "continuityGrace", "continuitySwitch", "continuityDays", "continuityClear", "continuityState", "continuityStatus", "continuityReceipt"} {
		m[name] = a.handle
	}
	return m
}

func (a ContinuityAdmin) handle(ctx context.Context, c Call) (json.RawMessage, error) {
	s := a.Deployment.Ledger
	if s == nil || !c.Principal().Human() {
		return nil, ErrDenied
	}
	if c.Action == "continuityStatus" {
		var in ticketArgs
		if decode(c.Args, &in) != nil || in.Ticket < 1 || in.Call != "" || in.Pause != "" || c.Expected != 0 || c.ID != queryID(c.Request) {
			return nil, ErrDenied
		}
		out, err := s.ContinuityStatus(ctx, c.Principal(), a.View, in.Ticket)
		if err != nil {
			return nil, ErrDenied
		}
		// 部署模式来自当前受信宿主，切换 Worker 不改变 Engine 位置。
		if out.Deployment != "" {
			out.Deployment = "local"
			if a.Deployment.Cloud {
				out.Deployment = "cloud"
			}
		}
		return json.Marshal(out)
	}
	if c.Principal().ID != a.Maintainer || !s.Maintainer(ctx, c.Principal()) {
		return nil, ErrDenied
	}
	who, err := provider.TrustManagementIdentity(c.Principal().ID, true)
	if err != nil {
		return nil, ErrDenied
	}
	admin := provider.WithManagementIdentity(store.WithManagementFingerprint(ctx, c.Fingerprint()), who)
	read := c.Action == "continuityState" || c.Action == "continuityReceipt"
	if read {
		if c.ID != queryID(c.Request) {
			return nil, ErrDenied
		}
		var out store.ContinuityReply
		if c.Action == "continuityReceipt" {
			var in Lookup
			if decode(c.Args, &in) != nil || !protocol.ValidRef(in.ID) || c.Expected != 0 {
				return nil, ErrDenied
			}
			out, err = s.ContinuityRead(admin, "", "", in.ID, 0)
		} else {
			var in ContinuityStateArgs
			if decode(c.Args, &in) != nil {
				return nil, ErrDenied
			}
			out, err = s.ContinuityRead(admin, in.Kind, in.Subject, "", c.Expected)
		}
		return continuityResult(out, err)
	}
	if !protocol.ValidRef(c.ID) || strings.HasPrefix(c.ID, "q-") || c.Expected < 0 {
		return nil, ErrDenied
	}
	if c.Action == "continuitySwitch" {
		var in ContinuitySwitchArgs
		if decode(c.Args, &in) != nil || in.Ref == "" || !protocol.ValidRef(in.Device) || c.Expected <= 0 {
			return nil, ErrDenied
		}
		change := store.SwitchBackChange{OperationID: c.ID, RoleKey: store.RoleKey{Ref: in.Ref, Epoch: c.Expected}, Local: store.RoleSite{Device: in.Device}}
		_, found, e := s.RecordedSwitchBack(admin, change)
		if e != nil {
			return continuityResult(nil, e)
		}
		if found {
			out, e := s.ContinuityRead(admin, "", "", c.ID, 0)
			return continuityResult(out, e)
		}
		if a.Local == nil || a.Session == nil || a.Clock == nil {
			return nil, ErrDenied
		}
		change.At, change.ClockTrusted = a.Clock()
		if !change.ClockTrusted || change.At.IsZero() {
			return nil, ErrDenied
		}
		change.Local, err = a.Local(ctx, change.RoleKey, in.Device)
		if err != nil || change.Local.Device != in.Device {
			return nil, ErrDenied
		}
		if _, err = a.Deployment.SwitchBack(admin, change, a.Session(change.RoleKey)); err != nil {
			return continuityResult(nil, err)
		}
		out, err := s.ContinuityRead(admin, "", "", c.ID, 0)
		return continuityResult(out, err)
	}
	in := store.ContinuityChange{OperationID: c.ID, Expected: c.Expected}
	switch c.Action {
	case "continuityPair":
		var arg Lookup
		if decode(c.Args, &arg) != nil || !label.MatchString(arg.ID) {
			return nil, ErrDenied
		}
		in.Kind, in.Subject = "pair", arg.ID
		out, found, e := s.RecordedContinuity(admin, in)
		if e != nil || found {
			return continuityResult(out, e)
		}
		if a.Devices == nil {
			return nil, ErrDenied
		}
		var ok bool
		in.Device, ok = a.Devices(ctx, arg.ID)
		if !ok || in.Device.ID != arg.ID {
			return nil, ErrDenied
		}
	case "continuityRevoke":
		var arg ContinuityDeviceArgs
		if decode(c.Args, &arg) != nil {
			return nil, ErrDenied
		}
		in.Kind, in.Subject = "revoke", arg.Device
	case "continuityPosition":
		var arg ContinuityPositionArgs
		if decode(c.Args, &arg) != nil {
			return nil, ErrDenied
		}
		in.Kind, in.Subject, in.Position = "position", arg.Role, arg.Position
	case "continuityGrace":
		var arg ContinuityGraceArgs
		if decode(c.Args, &arg) != nil {
			return nil, ErrDenied
		}
		in.Kind, in.Seconds = "grace", arg.Seconds
	case "continuityDays":
		var arg ContinuityDaysArgs
		if decode(c.Args, &arg) != nil {
			return nil, ErrDenied
		}
		in.Kind, in.Subject, in.Days = "days", arg.Project, arg.Days
	case "continuityClear":
		var arg ticketArgs
		if decode(c.Args, &arg) != nil || arg.Ticket < 1 || arg.Call != "" || arg.Pause != "" {
			return nil, ErrDenied
		}
		in.Kind, in.Subject = "clear", strconv.FormatInt(arg.Ticket, 10)
	default:
		return nil, ErrDenied
	}
	out, err := s.ChangeContinuity(admin, in)
	return continuityResult(out, err)
}

func continuityResult(out any, err error) (json.RawMessage, error) {
	if err == nil {
		return json.Marshal(out)
	}
	for _, known := range []error{protocol.ErrDenied, protocol.ErrConflict, store.ErrStale, provider.ErrManagementDenied, sql.ErrNoRows} {
		if errors.Is(err, known) {
			return nil, ErrDenied
		}
	}
	if strings.Contains(err.Error(), "continuity_id_conflict") {
		return nil, ErrDenied
	}
	return nil, ErrUnknown
}
