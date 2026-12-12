package contract

// ChangesRequest follows one selected task. Continuation and synchronization
// tokens have different lifetimes and must never be supplied together.
type ChangesRequest struct {
	TaskID     string `json:"task_id"`
	Kind       string `json:"kind,omitempty" jsonschema:"optional restriction to task or claim changes"`
	Projection string `json:"projection,omitempty" jsonschema:"compact omits status details and recording time"`
	Cursor     string `json:"cursor,omitempty" jsonschema:"continue an unfinished page set"`
	SyncToken  string `json:"sync_token,omitempty" jsonschema:"start after the last completed page set"`
	Limit      int    `json:"limit,omitempty" jsonschema:"1 to 50, default 20"`
	MaxBytes   int    `json:"max_bytes,omitempty"`
}

type Change struct {
	Kind         string `json:"kind"`
	ID           string `json:"id"`
	Revision     int64  `json:"revision"`
	Sequence     int64  `json:"sequence"`
	Position     int64  `json:"position"`
	Action       string `json:"action"`
	RecordedAt   string `json:"recorded_at,omitempty"`
	Status       string `json:"status,omitempty"`
	CheckpointID string `json:"checkpoint_id,omitempty"`
}

type ChangesResult struct {
	Page
	TaskID          string   `json:"task_id"`
	Changes         []Change `json:"changes"`
	SyncToken       string   `json:"sync_token,omitempty"`
	HistoryComplete bool     `json:"history_complete"`
	Notice          string   `json:"notice"`
}

func (r *ChangesResult) Trim() bool {
	if !dropLast(&r.Page, &r.Changes) {
		return false
	}
	r.SyncToken = ""
	return true
}
