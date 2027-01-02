//go:build (linux && !android) || (darwin && !ios)

package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
)

const stdinJSONLimit = 1 << 20

type command struct {
	flags          *flag.FlagSet
	args           []string
	stdin          io.Reader
	stdout, stderr io.Writer

	socket, adminSocket, config string
	maxBytes                    int
}

func (c *command) registerFlags() {
	fs := c.flags
	// A missing flag allows discovery. An explicitly empty path must never
	// redirect an operation to the default service or state directory.
	path := func(dst *string) func(string) error {
		return func(v string) error {
			if v == "" {
				return errors.New("empty path")
			}
			*dst = v
			return nil
		}
	}
	c.socket, c.adminSocket = os.Getenv("ICHNORA_SOCKET"), os.Getenv("ICHNORA_ADMIN_SOCKET")
	fs.Func("socket", "agent socket", path(&c.socket))
	fs.Func("admin-socket", "admin socket", path(&c.adminSocket))
	fs.Func("config", "service configuration", path(&c.config))
	fs.IntVar(&c.maxBytes, "max-bytes", 0, "response byte budget")
}

func (c *command) client(admin bool) (server.Client, error) {
	sock := c.socket
	if admin {
		sock = c.adminSocket
	}
	if sock == "" {
		cfg, err := config.Load(c.config)
		if err != nil {
			return server.Client{}, err
		}
		sock = cfg.AgentSocket
		if admin {
			sock = cfg.AdminSocket
		}
	}
	return server.Client{Socket: sock, Author: cmp.Or(os.Getenv("ICHNORA_AUTHOR"), "cli")}, nil
}

// list collects a repeatable string flag.
type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func decodeStdinJSON(stdin io.Reader, dst any) error {
	data, err := io.ReadAll(io.LimitReader(stdin, stdinJSONLimit+1))
	if err != nil {
		return contract.Errf(contract.CodeInvalid, "request is not valid JSON for this operation")
	}
	if len(data) > stdinJSONLimit {
		return contract.Errf(contract.CodeInvalid, "stdin JSON exceeds the %d-byte limit", stdinJSONLimit)
	}
	return contract.Decode(bytes.NewReader(data), dst)
}

// parse accepts flags before or after positional arguments.
func (c *command) parse() ([]string, bool) {
	rest := c.args
	var pos []string
	for {
		if err := c.flags.Parse(rest); err != nil {
			return nil, false
		}
		rest = c.flags.Args()
		if len(rest) == 0 {
			return pos, true
		}
		pos = append(pos, rest[0])
		rest = rest[1:]
	}
}

func (c *command) call(admin bool, op string, req any) int {
	cl, err := c.client(admin)
	if err != nil {
		fmt.Fprintln(c.stderr, "ichnora:", err)
		return 2
	}
	out, perr := cl.Call(context.Background(), op, req)
	if out == nil && perr != nil {
		out = contract.EncodeError(op, perr)
	}
	fmt.Fprintln(c.stdout, string(out))
	if perr != nil {
		return contract.ExitCode(perr.Code)
	}
	return 0
}
