package engine

import (
	"context"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// 每次只选一个角色。两端观测来自受信宿主，费用、名额及许可不能跨设备拼接。
// 全本地和云主机自身用进程内观测，云端访问个人电脑还要核注册代次。
type Locations struct {
	Local, Cloud store.RoleSite
	PreferCloud  bool
	At           time.Time
}

func (d Deployment) Place(ctx context.Context, in store.Preparation, loc Locations) (store.RolePlacement, error) {
	if d.Ledger == nil || loc.At.IsZero() || loc.Cloud.Generation != 0 ||
		(!d.Cloud && (loc.PreferCloud || loc.Local.Generation != 0)) ||
		(d.Cloud && loc.Local.Device != "" && (loc.Local.Generation <= 0 || loc.Local.Device == loc.Cloud.Device)) {
		return store.RolePlacement{}, protocol.ErrDenied
	}
	sites := []store.RoleSite{loc.Local}
	if d.Cloud {
		sites = append(sites, loc.Cloud)
		position, err := d.Ledger.RolePosition(ctx, in.Target.Role)
		if err != nil {
			return store.RolePlacement{}, err
		}
		if loc.PreferCloud || position == "cloud" {
			sites[0], sites[1] = sites[1], sites[0]
		}
	}
	return d.Ledger.PlaceRole(ctx, in, sites, "", loc.At)
}

// 工具能力单独查询，结果不授予写权限，也不要求设备有模型登录。
func (d Deployment) WorkspaceAvailable(ctx context.Context, a protocol.Assignment, device string, generation int64) (bool, error) {
	if !d.Cloud || d.Ledger == nil || generation <= 0 {
		return false, protocol.ErrDenied
	}
	return d.Ledger.WorkspaceAvailable(ctx, a, device, generation)
}
