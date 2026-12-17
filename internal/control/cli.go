package control

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"sovra/internal/store"
)

type Client struct {
	Name        string
	Credentials Credentials
	Engine      *x509.Certificate
}

func (c Client) Send(ctx context.Context, r Request) (Receipt, error) {
	return Send(ctx, c.Name, c.Credentials, c.Engine, r)
}

func command(args []string) (Request, error) {
	q := Request{ID: rand.Text()}
	if len(args) == 0 {
		return q, ErrDenied
	}
	if args[0] == "continuity" {
		return continuityCommand(args[1:])
	}
	q.Action = args[0]
	var body any
	switch q.Action {
	case "list":
		if len(args) != 1 {
			return q, ErrDenied
		}
		body = struct{}{}
	case "receipt":
		if len(args) != 2 || !label.MatchString(args[1]) {
			return q, ErrDenied
		}
		body = Lookup{args[1]}
	case "policy", "controls", "limit":
		if len(args) != 4 || args[2] != "--revision" || !label.MatchString(args[1]) {
			return q, ErrDenied
		}
		rev, e := strconv.ParseInt(args[3], 10, 64)
		if e != nil || rev < 0 || strconv.FormatInt(rev, 10) != args[3] {
			return q, ErrDenied
		}
		q.Expected = rev
		body = Lookup{args[1]}
	case "status", "pause", "stop", "resume", "cancel":
		if len(args) < 2 {
			return q, ErrDenied
		}
		id, e := strconv.ParseInt(args[1], 10, 64)
		if e != nil || id < 1 || strconv.FormatInt(id, 10) != args[1] {
			return q, ErrDenied
		}
		a := ticketArgs{Ticket: id}
		switch q.Action {
		case "cancel", "resume":
			if len(args) != 4 || !label.MatchString(args[3]) {
				return q, ErrDenied
			}
			if q.Action == "cancel" && args[2] == "--call" {
				a.Call = args[3]
			} else if q.Action == "resume" && args[2] == "--pause" {
				a.Pause = args[3]
			} else {
				return q, ErrDenied
			}
		default:
			if len(args) != 2 {
				return q, ErrDenied
			}
		}
		body = a
	default:
		return q, ErrDenied
	}
	q.Args, _ = json.Marshal(body)
	return q, nil
}

// RunCTL 每次最多发送一次。请求号写出失败也不能提交。
func RunCTL(ctx context.Context, args []string, out io.Writer, send func(context.Context, Request) (Receipt, error)) int {
	q, err := command(args)
	if err != nil || send == nil {
		fmt.Fprintln(out, "未提交")
		return 2
	}
	if _, err = fmt.Fprintln(out, "请求号", q.ID); err != nil {
		return 2
	}
	r, err := send(ctx, q)
	if errors.Is(err, ErrDenied) {
		if r.ID == "" {
			fmt.Fprintln(out, "未提交")
		} else {
			fmt.Fprintln(out, "拒绝")
		}
		return 1
	}
	var result store.TicketReply
	if err != nil || r.ID != q.ID || r.State != "ok" {
		fmt.Fprintln(out, "结果未确认")
		return 1
	}
	if strings.HasPrefix(q.Action, "continuity") {
		return printContinuity(q, r.Data, out)
	}
	if decode(r.Data, &result) != nil {
		fmt.Fprintln(out, "结果未确认")
		return 1
	}
	if _, err = fmt.Fprintln(out, string(r.Data)); err != nil {
		return 1
	}
	switch result.Decision {
	case "":
		if q.Action == "list" || q.Action == "status" {
			return 0
		}
	case "paused", "resumed", "stopped", "cancel_requested", "configured":
		if _, err = fmt.Fprintln(out, "原请求已生效"); err == nil {
			return 0
		}
	default:
		return 1
	}
	fmt.Fprintln(out, "结果未确认")
	return 1
}
