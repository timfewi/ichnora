//go:build (linux && !android) || (darwin && !ios)

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/mcpbridge"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (c *command) mcp() int {
	var role string
	c.flags.StringVar(&role, "role", "", "narrow the agent socket's roles, e.g. reader")
	if _, ok := c.parse(); !ok {
		return 2
	}
	cl, err := c.client(false)
	if err != nil {
		fmt.Fprintln(c.stderr, "ichnora:", err)
		return 2
	}
	// Without an override the bridge reports the name of the MCP client.
	cl.Role, cl.Author = role, os.Getenv("ICHNORA_AUTHOR")
	srv := mcpbridge.Server(contract.ReleaseVersion, cl)
	if err := srv.Run(context.Background(), &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(c.stderr, "ichnora mcp:", err)
		return 1
	}
	return 0
}
