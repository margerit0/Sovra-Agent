package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"sovra/internal/provider"
)

// Preference 只保存当前角色在指定设备的脱敏配置。nil 表示解除指定，仍保留修订。
type Preference struct {
	RunnerID, Role string
	Revision       int64
	Profile        *provider.Profile
}

func (p Preference) validate() error {
	if !provider.ValidAlias(p.RunnerID) || p.Role != "worker" && p.Role != "router" {
		return provider.ErrSwitchTarget
	}
	if p.Profile != nil {
		_, err := provider.Inspect(provider.InspectTarget{Role: p.Role, RunnerID: p.RunnerID, Client: p.Profile.Client, ProfileID: p.Profile.ID, ProfileRevision: p.Profile.Revision}, *p.Profile, nil)
		return err
	}
	return nil
}

func loadPreference(ctx context.Context, db rowReader, runner, role string) (Preference, error) {
	p := Preference{RunnerID: runner, Role: role}
	if err := p.validate(); err != nil {
		return Preference{}, err
	}
	var raw string
	err := db.QueryRowContext(ctx, "SELECT revision,profile FROM provider_preferences WHERE runner_id=? AND role=?", runner, role).Scan(&p.Revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return Preference{}, err
	}
	if err = json.Unmarshal([]byte(raw), &p.Profile); err != nil {
		return Preference{}, err
	}
	return p, p.validate()
}

func (s *Store) Preference(ctx context.Context, runner, role string) (Preference, error) {
	return loadPreference(ctx, s.reader, runner, role)
}

func withPreference(ctx context.Context, db rowReader, in provider.SelectionInput) (provider.SelectionInput, error) {
	p, err := loadPreference(ctx, db, in.RunnerID, in.Role)
	if err == nil && p.Profile != nil {
		in.RoleDefault = p.Profile
		in.Client = p.Profile.Client
	}
	return in, err
}

func (s *Store) WithPreference(ctx context.Context, in provider.SelectionInput) (provider.SelectionInput, error) {
	if in.Task != nil {
		return in, nil
	}
	return withPreference(ctx, s.reader, in)
}

func preferenceOperation(ctx context.Context, id, kind, target string, expected int64, runner string, p *provider.Profile) (managementOperation, error) {
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return managementOperation{}, err
	}
	if !provider.ValidAlias(id) {
		return managementOperation{}, provider.ErrManagementDenied
	}
	op := managementOperation{ID: id, Actor: actor, Kind: kind, Target: target, ExpectedRevision: expected}
	if p != nil {
		op.ProfileID = p.ID
	}
	op.Fingerprint, err = managementFingerprint(ctx, actor, struct {
		Runner  string
		Profile *provider.Profile
	}{runner, p})
	return op, err
}

func (s *Store) SetPreference(ctx context.Context, id string, in Preference) (Preference, error) {
	if err := in.validate(); err != nil {
		return Preference{}, err
	}
	op, err := preferenceOperation(ctx, id, "preference", in.RunnerID+":"+in.Role, in.Revision, in.RunnerID, in.Profile)
	if err != nil {
		return Preference{}, err
	}
	raw, err := json.Marshal(in.Profile)
	if err != nil {
		return Preference{}, err
	}
	var result Preference
	err = s.write(ctx, func(tx *sql.Tx) error {
		known, err := knownManagementOperation(ctx, tx, op)
		if err != nil {
			return err
		}
		result, err = loadPreference(ctx, tx, in.RunnerID, in.Role)
		if err != nil || known > 0 {
			return err
		}
		if in.Revision != result.Revision || in.Revision == math.MaxInt64 {
			return provider.ErrStaleRevision
		}
		if err = recordManagementOperation(ctx, tx, op, in.Revision+1, time.Now().UTC()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_preferences(runner_id,role,revision,profile,operation_id) VALUES(?,?,?,?,?)
 ON CONFLICT(runner_id,role) DO UPDATE SET revision=excluded.revision,profile=excluded.profile,operation_id=excluded.operation_id`, in.RunnerID, in.Role, in.Revision+1, string(raw), id)
		if err != nil {
			return err
		}
		result, err = loadPreference(ctx, tx, in.RunnerID, in.Role)
		return err
	})
	if err != nil {
		return Preference{}, err
	}
	return result, nil
}

// AssignProfile 只允许创建首版，已绑定的工作须经 Switch 冻结和复核。
func (s *Store) AssignProfile(ctx context.Context, id string, ref WorkRef, runner, role string, p provider.Profile, o *provider.Observation) (provider.Selection, error) {
	if id == "" {
		return provider.Selection{}, provider.ErrManagementDenied
	}
	return s.bind(ctx, ref, provider.SelectionInput{RunnerID: runner, Role: role, Client: p.Client, Task: &p}, o, id, 0)
}
