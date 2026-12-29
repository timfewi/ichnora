package policy

import "context"

// The bound read-only prototype does not support execution tracking.
func (*Policy) Observe(context.Context, string, string, string) Reading {
	return Reading{Status: "unsupported"}
}
func (*Policy) ProjectManifest(context.Context, string, string) ([]byte, Reading) {
	return nil, Reading{Status: "unsupported"}
}
