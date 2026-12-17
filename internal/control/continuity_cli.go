package control

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

func number(raw string) (int64, error) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != raw {
		return 0, ErrDenied
	}
	return n, nil
}

// 只构造有明确目标和修订的一次请求；设备、时钟与会话能力不来自参数。
func continuityCommand(args []string) (Request, error) {
	q := Request{ID: rand.Text()}
	if len(args) == 0 {
		return q, ErrDenied
	}
	args = append([]string(nil), args...)
	action := args[0]
	read := action == "state" || action == "status" || action == "receipt"
	if !read || action == "state" && len(args) >= 3 && args[len(args)-2] == "--revision" {
		if len(args) < 3 || args[len(args)-2] != "--revision" {
			return q, ErrDenied
		}
		var err error
		q.Expected, err = number(args[len(args)-1])
		if err != nil {
			return q, err
		}
		args = args[:len(args)-2]
	}
	var body any
	switch action {
	case "pair", "revoke":
		if len(args) != 2 || !label.MatchString(args[1]) || action == "revoke" && q.Expected == 0 {
			return q, ErrDenied
		}
		if action == "pair" {
			q.Action, body = "continuityPair", Lookup{args[1]}
		} else {
			q.Action, body = "continuityRevoke", ContinuityDeviceArgs{args[1]}
		}
	case "position":
		if len(args) != 3 || args[1] != "router" && args[1] != "worker" || args[2] != "local" && args[2] != "cloud" {
			return q, ErrDenied
		}
		q.Action, body = "continuityPosition", ContinuityPositionArgs{args[1], args[2]}
	case "grace":
		if len(args) != 2 {
			return q, ErrDenied
		}
		n, err := number(args[1])
		if err != nil || n > 9223372036 {
			return q, ErrDenied
		}
		q.Action, body = "continuityGrace", ContinuityGraceArgs{n}
	case "switch":
		if len(args) != 3 || len(args[1]) > 128 || args[1] == "" || !protocol.ValidRef(args[2]) || q.Expected == 0 {
			return q, ErrDenied
		}
		q.Action, body = "continuitySwitch", ContinuitySwitchArgs{args[1], args[2]}
	case "days":
		if len(args) != 2 && (len(args) != 4 || args[2] != "--project") {
			return q, ErrDenied
		}
		n, err := number(args[1])
		if err != nil || n > int64(int(^uint(0)>>1)) {
			return q, ErrDenied
		}
		in := ContinuityDaysArgs{Days: int(n)}
		if len(args) == 4 {
			in.Project = args[3]
		}
		q.Action, body = "continuityDays", in
	case "clear", "status":
		if len(args) != 2 || action == "clear" && q.Expected == 0 {
			return q, ErrDenied
		}
		n, err := number(args[1])
		if err != nil || n == 0 {
			return q, ErrDenied
		}
		q.Action, body = "continuityStatus", ticketArgs{Ticket: n}
		if action == "clear" {
			q.Action = "continuityClear"
		}
	case "state":
		if len(args) < 2 || len(args) > 3 {
			return q, ErrDenied
		}
		in := ContinuityStateArgs{Kind: args[1]}
		if len(args) == 3 {
			in.Subject = args[2]
		}
		q.Action, body = "continuityState", in
	case "receipt":
		if len(args) != 2 || !label.MatchString(args[1]) {
			return q, ErrDenied
		}
		q.Action, body = "continuityReceipt", Lookup{args[1]}
	default:
		return q, ErrDenied
	}
	if read {
		return ProviderQuery(q.Action, q.Expected, body)
	}
	q.Args, _ = json.Marshal(body)
	return q, nil
}

func printContinuity(q Request, data json.RawMessage, out io.Writer) int {
	if q.Action == "continuityStatus" {
		var result store.ContinuityStatus
		if decode(data, &result) == nil {
			if _, err := fmt.Fprintln(out, string(data)); err == nil {
				return 0
			}
		}
	} else {
		var result store.ContinuityReply
		if decode(data, &result) != nil {
			fmt.Fprintln(out, "结果未确认")
			return 1
		}
		if _, err := fmt.Fprintln(out, string(data)); err != nil {
			return 1
		}
		switch result.Decision {
		case "":
			if q.Action == "continuityState" {
				return 0
			}
		case "configured", "switched", "cleared":
			if _, err := fmt.Fprintln(out, "原请求已生效"); err == nil {
				return 0
			}
		case "clearing":
			fmt.Fprintln(out, "清理待核对")
			return 1
		case "stale":
			fmt.Fprintln(out, "修订已变化，原请求未生效")
			return 1
		}
	}
	fmt.Fprintln(out, "结果未确认")
	return 1
}
