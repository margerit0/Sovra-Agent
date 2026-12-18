package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"

	"sovra/internal/protocol"
)

type controlRecord struct {
	Version     int
	Fingerprint string
	Message     protocol.Envelope
}

func (j *LocalJournal) ForDevice(device string) bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.device == device && j.lock != nil && j.root.check() == nil
}

// RecordControl 只保存已认证连接的原消息。回执与退出、执行和通过结论分开。
func (j *LocalJournal) RecordControl(ctx context.Context, wire []byte) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	e, err := protocol.Decode(bytes.NewReader(wire), protocol.FromEngine)
	if err != nil || e.DeviceID != j.device || e.Type == "registered" {
		return nil, protocol.ErrDenied
	}
	if e.Type == "recorded" {
		return nil, nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	key, _ := json.Marshal([]any{e.Generation, e.ID})
	name := "wire-" + protocol.Digest(key) + ".json"
	var prior controlRecord
	err = j.read(name, &prior)
	if err == nil {
		if prior.Version != 1 || prior.Fingerprint != protocol.Digest(wire) {
			return nil, protocol.ErrConflict
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err = j.write(name, controlRecord{1, protocol.Digest(wire), e}); err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	refs := map[string]string{"ref_id": e.ID}
	var body map[string]json.RawMessage
	if json.Unmarshal(e.Body, &body) != nil {
		return nil, protocol.ErrEnvelope
	}
	for _, key := range []string{"ticket_id", "operation_id", "call_id", "decision_id"} {
		if raw, ok := body[key]; ok {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				return nil, protocol.ErrEnvelope
			}
			refs[key] = value
		}
	}
	raw, _ := json.Marshal(refs)
	return json.Marshal(protocol.Envelope{Version: 1, ID: "ack-" + protocol.Digest(wire), Type: "recorded", DeviceID: e.DeviceID, Generation: e.Generation, Body: raw})
}
