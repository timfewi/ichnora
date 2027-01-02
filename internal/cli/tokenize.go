//go:build (linux && !android) || (darwin && !ios)

package cli

import (
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
)

func (c *command) tokenize() int {
	objective := c.flags.Bool("objective", false, "show focused goal terms")
	pos, ok := c.parse()
	if !ok || len(pos) != 1 {
		fmt.Fprintln(c.stderr, "usage: ichnora tokenize [--objective] QUERY")
		return 2
	}
	return tokenize(pos[0], *objective, c.maxBytes, c.stdout)
}

func tokenize(text string, objective bool, maxBytes int, stdout io.Writer) int {
	limit := 512
	if objective {
		limit = 2048
	}
	budget, err := contract.Budget(maxBytes)
	if err == nil && (text == "" || !utf8.ValidString(text) || len(text) > limit) {
		err = contract.Errf(contract.CodeInvalid, "expected 1 to %d bytes of UTF-8", limit)
	}
	var out []byte
	if err == nil {
		out, err = contract.FitResponse("tokenize", core.Tokenize(text, objective), budget)
	}
	if err != nil {
		problem, ok := err.(*contract.Error)
		if !ok {
			problem = contract.Errf(contract.CodeInternal, "cannot encode search terms")
		}
		fmt.Fprintln(stdout, string(contract.EncodeError("tokenize", problem)))
		return contract.ExitCode(problem.Code)
	}
	fmt.Fprintln(stdout, string(out))
	return 0
}
