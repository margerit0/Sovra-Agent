package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"

	"sovra/internal/protocol"
	"sovra/internal/runner"
)

type RunnerHost struct {
	ConnectionRef, Device, JournalRef string
	Endpoint                          *protocol.Endpoint
	Capabilities                      protocol.Capabilities
	Journal                           *runner.LocalJournal
	Isolated                          bool
}

func (*RunnerHost) UnmarshalJSON([]byte) error { return ErrDisabled }
func (RunnerHost) Format(s fmt.State, _ rune)  { _, _ = io.WriteString(s, "local.RunnerHost") }

// RunnerApp 没有 Store、Scheduler 或模型启动器，不会在失联后成为第二 Engine。
type RunnerApp struct {
	control      *protocol.Control
	registration protocol.Envelope
}

func (*RunnerApp) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "local.RunnerApp") }

func OpenRunner(ctx context.Context, c RunnerConfig, h *RunnerHost) (*RunnerApp, error) {
	if c.Validate() != nil {
		return nil, ErrConfig
	}
	if h == nil || !h.Isolated || h.ConnectionRef != c.ConnectionRef || h.Device != c.DeviceRef || h.JournalRef != c.JournalRef ||
		h.Endpoint == nil || !h.Journal.ForDevice(h.Device) {
		return nil, ErrDisabled
	}
	body, err := json.Marshal(h.Capabilities)
	if err != nil {
		return nil, ErrConfig
	}
	wire, err := json.Marshal(protocol.Envelope{Version: 1, ID: "register", Type: "register", DeviceID: h.Device, Body: body})
	if err != nil {
		return nil, ErrConfig
	}
	if _, err = protocol.Decode(bytes.NewReader(wire), protocol.FromRunner); err != nil {
		return nil, ErrConfig
	}
	socket, err := h.Endpoint.DialControl(ctx)
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			_ = socket.Close()
		}
	}()
	if err = socket.Write(wire); err != nil {
		return nil, err
	}
	registered, err := socket.Receive()
	if err != nil {
		return nil, err
	}
	var allowed protocol.Capabilities
	if json.Unmarshal(registered.Body, &allowed) != nil || allowed.TrustRev != h.Capabilities.TrustRev || allowed.Slots > h.Capabilities.Slots {
		return nil, protocol.ErrDenied
	}
	for _, role := range allowed.Roles {
		if !slices.Contains(h.Capabilities.Roles, role) {
			return nil, protocol.ErrDenied
		}
	}
	for _, ref := range allowed.Workspaces {
		if !slices.Contains(h.Capabilities.Workspaces, ref) {
			return nil, protocol.ErrDenied
		}
	}
	if err = socket.StartQueue(ctx, protocol.FromRunner, h.Journal.RecordControl); err != nil {
		return nil, err
	}
	success = true
	return &RunnerApp{socket, registered}, nil
}

func (r *RunnerApp) Generation() int64              { return r.registration.Generation }
func (r *RunnerApp) Wait(ctx context.Context) error { return r.control.WaitQueue(ctx) }
func (r *RunnerApp) Close() error                   { return r.control.Close() }
