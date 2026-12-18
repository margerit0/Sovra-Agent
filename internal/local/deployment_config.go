package local

import (
	"bytes"
	"encoding/json"
	"io"
	"unicode/utf8"
)

type EngineConfig struct {
	Config
	TransportRef string `json:"transport_ref"`
}

type RunnerConfig struct {
	Version       int    `json:"version"`
	ConnectionRef string `json:"connection_ref"`
	DeviceRef     string `json:"device_ref"`
	JournalRef    string `json:"journal_ref"`
}

func deploymentFields(r io.Reader, names ...string) (map[string]json.RawMessage, error) {
	raw, err := io.ReadAll(io.LimitReader(r, (32<<10)+1))
	if err != nil || len(raw) > 32<<10 || !utf8.Valid(raw) || !json.Valid(raw) || uniqueValue(json.NewDecoder(bytes.NewReader(raw))) != nil {
		return nil, ErrConfig
	}
	fields, err := keys(raw, names...)
	if err != nil || len(fields) != len(names) {
		return nil, ErrConfig
	}
	return fields, nil
}

func ParseEngine(r io.Reader) (EngineConfig, error) {
	f, err := deploymentFields(r, "version", "ledger_ref", "source_ref", "project_ref", "control_ref", "repository", "scope", "router", "worker", "slots", "transport_ref")
	var c EngineConfig
	if err != nil || json.Unmarshal(f["transport_ref"], &c.TransportRef) != nil || !refPattern.MatchString(c.TransportRef) {
		return EngineConfig{}, ErrConfig
	}
	delete(f, "transport_ref")
	raw, err := json.Marshal(f)
	if err != nil {
		return EngineConfig{}, ErrConfig
	}
	c.Config, err = Parse(bytes.NewReader(raw))
	if err != nil {
		return EngineConfig{}, err
	}
	return c, nil
}

func (c RunnerConfig) Validate() error {
	if c.Version != 1 {
		return ErrConfig
	}
	for _, ref := range []string{c.ConnectionRef, c.DeviceRef, c.JournalRef} {
		if !refPattern.MatchString(ref) {
			return ErrConfig
		}
	}
	return nil
}

func ParseRunner(r io.Reader) (RunnerConfig, error) {
	f, err := deploymentFields(r, "version", "connection_ref", "device_ref", "journal_ref")
	var c RunnerConfig
	if err != nil {
		return c, err
	}
	raw, err := json.Marshal(f)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Validate() != nil {
		return RunnerConfig{}, ErrConfig
	}
	return c, nil
}
