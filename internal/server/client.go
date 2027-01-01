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
	Role string
	// Author labels written records with the calling client.
	Author  string
	Timeout time.Duration
}

const maxResponse = contract.MaxSocketResponse

// Requests reports whether the client asks for a role. The socket decides
// whether to grant it.
func (c Client) Requests(role contract.Role) bool {
	return requested(c.Role, role)
}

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
	if author := contract.Author(c.Author); author != "" {
		httpReq.Header.Set(AuthorHeader, author)
	}
	// A socket request has exactly one destination. Following a redirect
	// could submit the same mutation a second time.
	resp, err := transport.RoundTrip(httpReq)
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
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, contract.Errf(contract.CodeUnavailable, "incomplete service response. The outcome is unknown")
	}
	invalid := contract.Errf(contract.CodeInternal, "invalid service response. The outcome is unknown")
	var env struct {
		Contract string          `json:"contract"`
		OK       *bool           `json:"ok"`
		Op       string          `json:"op"`
		Result   json.RawMessage `json:"result"`
		Error    *contract.Error `json:"error"`
	}
	if len(out) > maxResponse || !contract.UnambiguousObject(out) || json.Unmarshal(out, &env) != nil ||
		env.OK == nil || env.Contract != contract.Version || env.Op != op {
		return nil, invalid
	}
	if !*env.OK {
		if env.Error == nil || env.Error.Code == "" || env.Error.Message == "" || len(env.Result) != 0 {
			return nil, invalid
		}
		return out, env.Error
	}
	// Projects returns an array. All other operations return objects.
	shape := byte('{')
	if op == "projects" {
		shape = '['
	}
	if resp.StatusCode != http.StatusOK || env.Error != nil || len(env.Result) == 0 || env.Result[0] != shape {
		return nil, invalid
	}
	return out, nil
}
