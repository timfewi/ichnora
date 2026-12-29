package core

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

// Account for every automatic input that a future worktree snapshot may
// need. Older runs invalidated by the manifest just read need no more scans.
func (b *board) automaticInputs() map[watchKey]bool {
	paths := make(map[watchKey]bool)
	for _, x := range b.Runs {
		if x.Job.InvalidatedBy != "" || b.shadowedConfig(x.Job) != "" || slices.ContainsFunc(x.Job.Inputs, func(w contract.Watch) bool {
			return b.difference(w) != ""
		}) {
			continue
		}
		for _, w := range x.Job.Inputs {
			if w.Automatic {
				paths[watchKey{w.Path, w.Kind}] = true
			}
		}
	}
	return paths
}

func (b *board) addProjectInput(j *contract.Job, automatic map[watchKey]bool, path string) string {
	if strings.ContainsAny(path, "*?[\\") {
		return "input_denied"
	}
	kind := "file"
	if strings.HasSuffix(path, "/") {
		kind = "tree"
		path = strings.TrimSuffix(path, "/")
	}
	for _, w := range j.Inputs {
		if w.Path == path && w.Kind == kind {
			return ""
		}
	}
	key := watchKey{path, kind}
	if len(j.Inputs) >= contract.MaxWatches || len(mustJSON(path)) > 1026 || !automatic[key] && len(automatic) >= contract.MaxWatches {
		return "input_limit"
	}
	automatic[key] = true
	b.sample(path, kind, time.Time{})
	r := b.readings[key]
	if r.Status != "ok" {
		return "input_" + r.Status
	}
	j.Inputs = append(j.Inputs, contract.Watch{Automatic: true, Name: "manifest", Path: path, Kind: kind, Reading: r})
	return ""
}

// Match Checkflow discovery without reading commands or invoking the runner.
var checkflowConfigs = []string{".husky/checks/config.json", ".checkflow/config.json", ".project-checks.json"}

// A new higher-priority file changes the effective configuration even if
// the previously recorded file still exists with the same digest.
func configPriority(j contract.Job) (string, []string) {
	if j.Profile != "" {
		for i, path := range checkflowConfigs {
			for _, input := range j.Inputs {
				if input.Kind == "file" && input.Path == path {
					if input.Automatic {
						return path, checkflowConfigs[:i]
					}
					return input.Name, checkflowConfigs[:i]
				}
			}
		}
	}
	return "", nil
}

func (b *board) shadowedConfig(j contract.Job) string {
	// Stored invalidation must name an input of the original job.
	original, higher := configPriority(j)
	for _, path := range higher {
		if reading, ok := b.readings[watchKey{path, "file"}]; ok && reading.Status != "missing" {
			return original
		}
	}
	return ""
}

// input_paths is a relevance hint. Record only a reason code for an unsafe
// or unavailable declaration. Never persist an unapproved path.
func (b *board) projectInputs(j *contract.Job) string {
	for _, file := range checkflowConfigs {
		data, reading := b.policy.ProjectManifest(b.ctx, b.root, file)
		if reading.Status == "missing" {
			b.readings[watchKey{file, "file"}] = reading
			continue
		}
		if reading.Status == "too_large" {
			// The manifest decoder has a lower cap than ordinary file watches.
			b.sample(file, "file", time.Time{})
			return "manifest_too_large"
		}
		// The declarations and digest come from the same pinned read, including
		// when the manifest is also an explicit input.
		b.readings[watchKey{file, "file"}] = reading
		if reading.Status != "ok" {
			return "manifest_" + reading.Status
		}
		return b.declaredInputs(j, file, data)
	}
	return "manifest_missing"
}

func (b *board) declaredInputs(j *contract.Job, file string, data []byte) string {
	var manifest struct {
		Version int
		Checks  []struct {
			Profiles []string
			Paths    []string `json:"input_paths"`
		}
	}
	if !contract.UnambiguousObject(data) || json.Unmarshal(data, &manifest) != nil || manifest.Version < 2 || manifest.Version > 3 {
		return "manifest_invalid"
	}
	automatic := b.automaticInputs()
	if issue := b.addProjectInput(j, automatic, file); issue != "" {
		return issue
	}
	selected, complete := false, true
	for _, check := range manifest.Checks {
		if !slices.Contains(check.Profiles, j.Profile) {
			continue
		}
		selected = true
		if len(check.Paths) == 0 {
			complete = false
		}
		for _, path := range check.Paths {
			if issue := b.addProjectInput(j, automatic, path); issue != "" {
				return issue
			}
		}
	}
	if !selected || !complete {
		return "manifest_incomplete"
	}
	j.Coverage = "declared_only"
	return ""
}
