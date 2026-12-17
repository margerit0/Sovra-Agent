package engine

import (
	"slices"
	"sovra/internal/store"
)

// EvidencePart 由受信来源在发送前逐片分类。默认不留存。
type EvidencePart struct {
	HandoffPart
	Necessary, Approved bool
}

func EvidenceBody(parts []EvidencePart) ([]byte, error) {
	var selected []HandoffPart
	for _, part := range parts {
		if part.Necessary && part.Approved && !part.Sensitive {
			selected = append(selected, part.HandoffPart)
		}
	}
	if !validHandoffParts(selected, maxHandoffBytes) || publicHandoffText(selected) == "" {
		return nil, ErrHandoff
	}
	return []byte(publicHandoffText(selected)), nil
}

// EvidencePermit 是当前来源许可的一部分。许可不能跨受众、用途或内容版本拼接。
type EvidencePermit struct {
	Audience, Scope, Version, Kind, Digest string
	Retain                                 bool
}

func (c *HandoffCatalog) CleanEvidence(b []byte) bool {
	return validHandoffParts([]HandoffPart{{Text: string(b)}}, maxHandoffBytes)
}

func (c *HandoffCatalog) CheckEvidence(f store.HandoffFacts, r store.EvidenceRef, digest string, save bool) (func(), bool) {
	if c == nil || !validHandoffRef(r.Audience) || !validHandoffRef(r.Scope) || !validHandoffRef(r.Version) || !validHandoffRef(r.ID) || !validHandoffRoutes(f.Routes) || !c.mu.TryRLock() {
		return nil, false
	}
	deny := func() (func(), bool) { c.mu.RUnlock(); return nil, false }
	v := handoffView{evidence: true, facts: f, catalog: c, origins: map[string]store.HandoffOrigin{}, memo: map[string]handoffProjection{}, visiting: map[string]bool{}}
	for _, o := range f.Origins {
		v.origins[o.Ref] = o
	}
	p := v.project(r.ID)
	if c.materials[r.ID].material.Kind != "evidence" || !p.readable || p.entry.State == "unverified" || p.entry.Source != r.Origin || p.origin.Version != "" && p.origin.Version != r.Version {
		return deny()
	}
	// F02 已核对全部直接及间接来源。每个来源还须有单条覆盖完整路径和该受众的许可。
	for ref := range v.memo {
		m := c.materials[ref]
		if ref != r.ID && m.material.Kind == "evidence" {
			return deny()
		}
		if !slices.ContainsFunc(m.access, func(a HandoffAccess) bool {
			permit := a.Evidence
			if a.Target != r.Target || permit.Scope != r.Scope || permit.Audience != r.Audience || save && !permit.Retain {
				return false
			}
			if ref == r.ID && (permit.Version != r.Version || permit.Kind != r.Kind || permit.Digest != digest) {
				return false
			}
			for _, route := range f.Routes {
				if !slices.Contains(a.Routes, route) {
					return false
				}
			}
			return true
		}) {
			return deny()
		}
	}
	return c.mu.RUnlock, true
}
