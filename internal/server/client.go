package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

// Client calls the service over its Unix socket. It never falls back to
// opening the database or to a network service.
type Client struct {
	Socket string
	// Role optionally narrows the socket's roles (comma-separated).
	Role    string
	Timeout time.Duration
}

const maxResponse = 2 << 20

// Call sends one operation and returns the raw, already bounded response.
func (c Client) Call(ctx context.Context, op string, req any) ([]byte, *contract.Error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, contract.Errf(contract.CodeInvalid, "request cannot be encoded")
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	unavailable := contract.Errf(contract.CodeUnavailable, "the Ichnora service socket is unavailable. No request was sent")
	if c.Socket == "" {
		return nil, unavailable
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", c.Socket)
		},
		DisableKeepAlives: true,
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://ichnora/v2/"+op, bytes.NewReader(body))
	if err != nil {
		return nil, contract.Errf(contract.CodeInvalid, "invalid operation")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.Role != "" {
		httpReq.Header.Set(RoleHeader, c.Role)
	}
	resp, err := (&http.Client{Transport: transport}).Do(httpReq)
	if err != nil {
		var transportErr *net.OpError
		if errors.As(err, &transportErr) && transportErr.Op == "dial" {
			return nil, unavailable
		}
		// Once connected the writer may have committed even if the
		// client never received a single response byte.
		return nil, contract.Errf(contract.CodeUnavailable, "no service response. The outcome is unknown")
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, contract.Errf(contract.CodeUnavailable, "incomplete service response. The outcome is unknown")
	}
	var env contract.Response
	if json.Unmarshal(out, &env) != nil {
		return nil, contract.Errf(contract.CodeInternal, "invalid service response. The outcome is unknown")
	}
	if !env.OK {
		if env.Error == nil {
			env.Error = contract.Errf(contract.CodeInternal, "unknown service error")
		}
		return out, env.Error
	}
	return out, nil
}
