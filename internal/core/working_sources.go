package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/evidence"
)

type workingSource struct {
	fileCheck
	data []byte
}

func (c *Core) workingSource(s Scope, path string, cache *sourceCache) workingSource {
	file, err := c.pol.OpenSource(s.Root, path)
	if err != nil {
		return workingSource{fileCheck: fileCheck{err: err}}
	}
	defer file.Close()
	const limit = 1 << 20
	resolved, pathErr := filepath.Rel(s.Root, file.Name())
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if pathErr != nil || err != nil || len(data) > limit || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return workingSource{fileCheck: fileCheck{err: contract.Errf(contract.CodeInvalid, "working source must be readable UTF-8 text up to 1 MiB")}}
	}
	f := cache.record(documentKey{s.Root, path}, fileCheck{digest: digestBytes(data), resolved: resolved})
	return workingSource{f, data}
}

// Keep line endings, including CRLF. A trailing newline does not start an empty line.
func (f workingSource) span(start, end int) ([]byte, bool) {
	first, pos := 0, 0
	for line := 1; pos < len(f.data); line++ {
		if line == start {
			first = pos
		}
		n := bytes.IndexByte(f.data[pos:], '\n')
		if n < 0 {
			pos = len(f.data)
		} else {
			pos += n + 1
		}
		if line == end {
			return f.data[first:pos], true
		}
	}
	return nil, false
}

func (c *Core) prepareSet(s Scope, w contract.WorkingSet) (*contract.WorkingSet, error) {
	w.Required, w.Optional = slices.Clone(w.Required), slices.Clone(w.Optional)
	files := map[string]workingSource{}
	var cache sourceCache
	for _, list := range [][]contract.Requirement{w.Required, w.Optional} {
		for i, ref := range list {
			if ref.Fidelity != "exact" {
				continue
			}
			f, ok := files[ref.Path]
			if !ok {
				f = c.workingSource(s, ref.Path, &cache)
				if f.err != nil {
					return nil, f.err
				}
				files[ref.Path] = f
			}
			if ref.SHA256 != "" && ref.SHA256 != f.digest {
				return nil, contract.Errf(contract.CodeConflict, "working source digest changed; verify before checkpointing")
			}
			if data, ok := f.span(ref.Start, ref.End); !ok || len(data) > 64<<10 {
				return nil, contract.Errf(contract.CodeInvalid, "working span must exist and fit 64 KiB")
			}
			list[i].SHA256 = f.digest
		}
	}
	return &w, nil
}

func checkSetClaims(ctx context.Context, q querier, s Scope, w *contract.WorkingSet, a *acknowledgement) error {
	for _, ref := range w.References() {
		if ref.ClaimID == "" {
			continue
		}
		if _, ok, err := inScopeClaim(ctx, q, s, ref.ClaimID); err != nil {
			return err
		} else if !ok {
			return errRef
		}
		a.include("claim", ref.ClaimID)
	}
	return nil
}

type workingEvidence struct {
	files     map[string]workingSource
	claims    map[string]contract.Material
	available map[string]bool
}

// A configured excerpt tool is an additional gate, never a fallback for a
// failed policy check. Only the digest-checked local bytes enter the packet.
func (ev *evaluator) excerptAllowed(s Scope, r contract.Requirement) bool {
	if !ev.c.tools.Configured("agent-evidence") {
		return true
	}
	if ev.toolUsed >= maxToolCalls {
		return false
	}
	ev.toolUsed++
	out := ev.c.tools.Read(ev.ctx, s.Root, r.Path, r.Start, r.End-r.Start+1, 64<<10, r.SHA256)
	var result struct {
		OK        *bool           `json:"ok"`
		Status    string          `json:"status"`
		Truncated bool            `json:"truncated"`
		Error     json.RawMessage `json:"error"`
	}
	if out.Status != evidence.OK || !contract.UnambiguousObject(out.Output) || json.Unmarshal(out.Output, &result) != nil || result.Truncated || result.Error != nil {
		return false
	}
	return (result.OK == nil || *result.OK) && (result.Status == "ok" || result.Status == "" && result.OK != nil)
}

func (ev *evaluator) workingEvidence(db querier, s Scope, cp *contract.Checkpoint, w *contract.WorkingSet, p *contract.Packet) (*workingEvidence, error) {
	e := &workingEvidence{map[string]workingSource{}, map[string]contract.Material{}, map[string]bool{}}
	refs := w.References()
	for _, ref := range refs {
		if ref.ClaimID != "" {
			e.claims[ref.ClaimID] = contract.Material{}
		} else if _, ok := e.files[ref.Path]; !ok {
			e.files[ref.Path] = ev.c.workingSource(s, ref.Path, &ev.files)
		}
	}
	claims, err := ev.taskEvidence(db, s, p.TaskID, cp.Decisions, e.claims)
	if err != nil {
		return nil, err
	}
	for _, cl := range claims {
		if cl.group == "conflict" {
			p.Conflicts = append(p.Conflicts, cl.line)
		}
	}
	for i, ref := range refs {
		available, stale := false, false
		if ref.ClaimID != "" {
			available = e.claims[ref.ClaimID].ClaimID != ""
			stale = slices.ContainsFunc(claims, func(cl decided) bool { return cl.line.Ref == ref.ClaimID && cl.group != "working" })
		} else {
			f := e.files[ref.Path]
			stale = f.err == nil && f.digest != ref.SHA256
			if f.err == nil && !stale {
				data, ok := f.span(ref.Start, ref.End)
				if !ok || len(data) > 64<<10 {
					return nil, contract.InvalidStoredData()
				}
				hidden, err := hiddenClaimSpans(ev.ctx, db, s, string(data))
				if err != nil {
					return nil, err
				}
				available = len(hidden) == 0 && ev.excerptAllowed(s, ref)
			}
		}
		e.available[ref.ID] = available
		if i >= len(w.Required) {
			p.Omitted = append(p.Omitted, ref.ID)
		} else if !available {
			p.Missing = append(p.Missing, ref.ID)
			if stale {
				p.Stale = append(p.Stale, ref.ID)
			}
		}
	}
	return e, nil
}

// Merge only overlapping ranges of the same source. Each original span stays
// addressable inside the union, even if an optional span joins two groups.
func (e *workingEvidence) material(refs []contract.Requirement) []contract.Material {
	var out []contract.Material
	ordered := slices.Clone(refs)
	slices.SortStableFunc(ordered, func(a, b contract.Requirement) int {
		if a.Path < b.Path {
			return -1
		}
		if a.Path > b.Path {
			return 1
		}
		return a.Start - b.Start
	})
	for len(ordered) > 0 {
		r := ordered[0]
		ordered = ordered[1:]
		if r.ClaimID != "" {
			m := e.claims[r.ClaimID]
			m.ID = r.ID
			out = append(out, m)
			continue
		}
		m := contract.Material{Path: r.Path, Version: r.SHA256}
		end := r.End
		m.Spans = append(m.Spans, contract.Span{ID: r.ID, Start: r.Start, End: end})
		for len(ordered) > 0 && ordered[0].Path == r.Path && ordered[0].Start <= end {
			next := ordered[0]
			m.Spans = append(m.Spans, contract.Span{ID: next.ID, Start: next.Start, End: next.End})
			end = max(end, next.End)
			ordered = ordered[1:]
		}
		data, _ := e.files[r.Path].span(r.Start, end)
		m.Text = string(data)
		out = append(out, m)
	}
	return out
}
