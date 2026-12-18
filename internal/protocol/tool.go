package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

// ToolRequest 只关联原账本的动作；不携带路径、编辑正文或执行许可。
type ToolRequest struct {
	Ticket    string `json:"ticket_id"`
	Operation string `json:"operation_id"`
	Call      string `json:"call_id"`
	Attempt   string `json:"attempt_id"`
	Workspace string `json:"workspace_ref"`
	Expected  string `json:"expected_ref"`
	Request   string `json:"request_ref"`
	Epoch     int64  `json:"epoch"`
	Revision  int64  `json:"instruction_rev"`
	Action    Action `json:"action"`
}

func toolRequest(c Call) ToolRequest {
	return ToolRequest{Ticket: strconv.FormatInt(c.TicketID, 10), Operation: c.Operation.ID, Call: c.CallID,
		Attempt: c.AttemptID, Workspace: c.Workspace.ID, Expected: c.Operation.Expected,
		Request: fmt.Sprintf("%x", c.Fingerprint()), Epoch: c.Epoch, Revision: c.Instruction, Action: c.Operation.Action}
}

func ToolMessage(c Call, device string, generation int64, id string) ([]byte, error) {
	if c.TicketID <= 0 || c.CallID == "" || !c.Allows(c.Operation) {
		return nil, ErrDenied
	}
	body, err := json.Marshal(toolRequest(c))
	if err != nil {
		return nil, ErrEnvelope
	}
	wire, err := json.Marshal(Envelope{Version: 1, ID: id, Type: "request_tool", DeviceID: device, Generation: generation, Body: body})
	if err != nil {
		return nil, ErrEnvelope
	}
	if _, err = Decode(bytes.NewReader(wire), FromEngine); err != nil {
		return nil, err
	}
	return wire, nil
}

func MatchesTool(e Envelope, c Call) bool {
	var body ToolRequest
	return e.Type == "request_tool" && json.Unmarshal(e.Body, &body) == nil && body == toolRequest(c)
}
