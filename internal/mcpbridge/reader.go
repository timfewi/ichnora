package mcpbridge

import (
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	taskReads = "resume (builds the selected task's working context), or with recovery_v1 recover (reviews the last accepted state of task_id or of this worktree's only unfinished task)."
	simReads  = "Read a problem's attempts with history. With sim_compare_v1, use compare with left and right attempt keys to recheck both evidence files."
)

// readerTools leaves writes out of the advertised tools. Every handler stays
// registered, so a direct write still reaches the service and is forbidden.
func readerTools(tools []*mcp.Tool) []*mcp.Tool {
	var listed []*mcp.Tool
	for _, tool := range tools {
		reader := *tool
		switch tool.Name {
		case "memory_capture", "memory_update":
			continue
		case "memory_task":
			reader.Description = "Task actions: list, " + taskReads
			reader.InputSchema = readerSchema(taskSchema(), []any{"list", "resume", "recover"}, "action", "task_id", "cursor", "limit", "max_bytes")
		case "memory_sim":
			reader.Description = simReads
			reader.InputSchema = readerSchema(simSchema(), []any{"history", "compare"}, "action", "problem", "left", "right", "offset", "limit", "max_bytes")
		}
		listed = append(listed, &reader)
	}
	return listed
}

// readerSchema narrows a schema to the read actions and their fields.
func readerSchema(s *jsonschema.Schema, actions []any, fields ...string) *jsonschema.Schema {
	properties := map[string]*jsonschema.Schema{}
	for _, name := range fields {
		properties[name] = s.Properties[name]
	}
	s.Properties, s.PropertyOrder = properties, fields
	s.Properties["action"].Enum = actions
	return s
}
