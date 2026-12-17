package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// Transfer 来自受信宿主，线上只带不透明编号及完整描述的指纹。
type Transfer struct {
	ID, DeviceID                                         string
	Generation, TicketID                                 int64
	Direction, Purpose, ContentRef, VersionRef, ScopeRef string
	Size                                                 int
	Digest                                               string
	ExpiresAt                                            int64 // Unix 纳秒
}

const MaxTransfer = 4 << 20

func (x Transfer) Valid() bool {
	for _, ref := range []string{x.ID, x.DeviceID, x.Purpose, x.ContentRef, x.VersionRef, x.ScopeRef} {
		if !ValidRef(ref) {
			return false
		}
	}
	return x.Generation > 0 && x.TicketID > 0 && x.Size > 0 && x.Size <= MaxTransfer && len(x.Digest) == 64 && (x.Direction == "upload" || x.Direction == "download")
}
func (x Transfer) fingerprint() string   { b, _ := json.Marshal(x); return Digest(b) }
func (x Transfer) Matches(b []byte) bool { return len(b) == x.Size && Digest(b) == x.Digest }

// TransferGate 每次根据当前设备、执行权、资料许可和期限裁决。
// Claim 不得重复领取。Complete 只允许一次进程内接收，重投返回原回执。
type TransferGate interface {
	Inspect(context.Context, Device, string) (Transfer, string, error)
	Claim(context.Context, Device, Transfer) error
	Abort(context.Context, Transfer, int) error
	Progress(context.Context, Device, Transfer, int) error
	Complete(context.Context, Device, Transfer, []byte) error
	Download(context.Context, Transfer) ([]byte, error)
}

func TransferHandler(g TransferGate) http.Handler {
	slots := make(chan struct{}, 2)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Connection", "close")
		deny := func() { http.Error(w, "denied", 403) }
		d, ok := Peer(r)
		if !ok || g == nil || r.URL.RequestURI() != "/body" || len(r.Header.Values("Transfer-ID")) != 1 || len(r.Header.Values("Transfer-Proof")) != 1 || len(r.TransferEncoding) != 0 {
			deny()
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			deny()
			return
		}
		ctx := r.Context()
		x, state, err := g.Inspect(ctx, d, r.Header.Get("Transfer-ID"))
		if err != nil || !x.Valid() || x.DeviceID != d.ID || r.Header.Get("Transfer-Proof") != x.fingerprint() {
			deny()
			return
		}
		if r.Method == http.MethodPost && r.ContentLength == 0 {
			if state != "published" && (x.Direction != "download" || g.Complete(ctx, d, x, nil) != nil) {
				deny()
				return
			}
			w.WriteHeader(204)
			return
		}
		upload := x.Direction == "upload"
		if state != "ready" || upload && (r.Method != "PUT" || r.ContentLength != int64(x.Size)) || !upload && (r.Method != "GET" || r.ContentLength != 0) || g.Claim(ctx, d, x) != nil {
			deny()
			return
		}
		moved := 0
		finished := false
		defer func() {
			if !finished {
				// 即使对端已断开也要补记本地读写进度。结果不明时原编号不能再领取。
				audit, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				defer cancel()
				_ = g.Abort(audit, x, moved)
			}
		}()
		ctl := http.NewResponseController(w)
		deadline := time.Now().Add(15 * time.Second)
		if limit := time.Unix(0, x.ExpiresAt); limit.Before(deadline) {
			deadline = limit
		}
		if ctl.SetReadDeadline(deadline) != nil || ctl.SetWriteDeadline(deadline) != nil {
			deny()
			return
		}
		var b []byte
		if upload {
			b = make([]byte, x.Size)
		} else {
			b, err = g.Download(ctx, x)
			if err != nil || !x.Matches(b) {
				deny()
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		// 每连接每 16 KiB 至少等 8 ms。等待和网络操作均不占账本写锁。
		for pos := 0; pos < x.Size; {
			end := min(pos+16*1024, x.Size)
			select {
			case <-ctx.Done():
				return
			case <-time.After(8 * time.Millisecond):
			}
			if g.Progress(ctx, d, x, pos) != nil {
				if pos == 0 || upload {
					w.Header().Del("Content-Length")
					deny()
				}
				return
			}
			part := b[pos:end]
			var n int
			if upload {
				n, err = io.ReadFull(r.Body, part)
			} else {
				n, err = w.Write(part)
				if err == nil {
					err = ctl.Flush()
				}
			}
			moved += n
			if err != nil {
				if upload {
					deny()
				}
				return
			}
			pos = end
		}
		if g.Progress(ctx, d, x, x.Size) != nil {
			if upload {
				deny()
			}
			return
		}
		if upload {
			if !x.Matches(b) || g.Complete(ctx, d, x, b) != nil {
				deny()
				return
			}
			w.WriteHeader(204)
		}
		finished = true
	})
}

// TransferBody 的下载数据仅在接收方核实摘要并取得最终确认后返回。
// 回执丢失可用 ConfirmTransfer 查询同一次发布，不重新传输。
func (e *Endpoint) TransferBody(ctx context.Context, x Transfer, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if !x.Valid() {
		return nil, ErrDenied
	}
	method := "GET"
	if x.Direction == "upload" {
		if !x.Matches(body) {
			return nil, ErrDenied
		}
		method = "PUT"
	} else if len(body) != 0 {
		return nil, ErrDenied
	}
	res, err := e.bodyRequest(ctx, x, method, body)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if method == "PUT" {
		if res.StatusCode != 204 {
			return nil, ErrDenied
		}
		return nil, nil
	}
	if res.StatusCode != 200 || res.ContentLength > int64(x.Size) {
		return nil, ErrDenied
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(x.Size+1)))
	if err != nil || !x.Matches(data) || e.ConfirmTransfer(ctx, x) != nil {
		return nil, ErrDenied
	}
	return data, nil
}
func (e *Endpoint) ConfirmTransfer(ctx context.Context, x Transfer) error {
	res, err := e.bodyRequest(ctx, x, "POST", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 204 {
		return ErrDenied
	}
	return nil
}
func (e *Endpoint) bodyRequest(ctx context.Context, x Transfer, method string, b []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "https://"+e.address+"/body", bytes.NewReader(b))
	if err != nil || req.Host != e.address || req.URL.User != nil || !x.Valid() {
		return nil, ErrDenied
	}
	if method == "PUT" {
		req.Header.Set("Expect", "100-continue")
	}
	req.Header.Set("Transfer-ID", x.ID)
	req.Header.Set("Transfer-Proof", x.fingerprint())
	return e.roundTrip(req)
}
