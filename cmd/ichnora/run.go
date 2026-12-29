//go:build (linux && !android) || (darwin && !ios)

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
)

// Only explicit machine output is inspected. Keep forwarding the complete
// stream even if a report exceeds the local decoding limit.
type reportBuffer struct{ buf bytes.Buffer }

const reportLimit = 1 << 20

func (b *reportBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() <= reportLimit {
		b.buf.Write(p[:min(len(p), reportLimit+1-b.buf.Len())])
	}
	return len(p), nil
}

func (b *reportBuffer) report(profile string) *contract.CheckReport {
	var data struct {
		Version int
		Profile string
		Mode    string
		contract.CheckReport
	}
	if b.buf.Len() > reportLimit || !contract.UnambiguousObject(b.buf.Bytes()) || json.Unmarshal(b.buf.Bytes(), &data) != nil ||
		data.Version != 1 || data.Mode != "" && data.Mode != "summary" ||
		profile != "" && data.Profile != "" && data.Profile != profile || !data.Valid() {
		return &contract.CheckReport{Status: "unavailable"}
	}
	return &data.CheckReport
}

// The runner accepts flags on either side of the profile. Recognize only
// one-shot checks. Never change argv or infer outcomes from terminal text.
func projectCheck(argv []string) (profile string, structured bool) {
	if len(argv) == 0 {
		return "", false
	}
	switch filepath.Base(argv[0]) {
	case "checkflow", "project-check":
	default:
		return "", false
	}
	for _, arg := range argv[1:] {
		switch arg {
		case "fast", "full", "baseline":
			if profile != "" {
				return "", false
			}
			profile = arg
		case "--json", "--summary":
			structured = true
		case "--":
		default:
			return "", false
		}
	}
	if profile == "" {
		return "", false
	}
	if profile == "baseline" {
		return "", structured // No manifest-selected inputs.
	}
	return profile, structured
}

func runTracked(ctx context.Context, cl server.Client, start contract.TrackRequest, argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	profile, structured := projectCheck(argv)
	start.Profile = profile
	raw, problem := cl.Call(ctx, "track", start)
	if problem != nil {
		fmt.Fprintln(stderr, problem)
		return contract.ExitCode(problem.Code)
	}
	var response struct{ Result contract.TrackReceipt }
	if json.Unmarshal(raw, &response) != nil || response.Result.Token == "" || response.Result.ID == "" {
		fmt.Fprintln(stderr, "invalid execution receipt")
		return 1
	}
	update := contract.TrackRequest{Action: "heartbeat", ID: response.Result.ID, Token: response.Result.Token}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	var buffer reportBuffer
	if structured {
		cmd.Stdout = io.MultiWriter(stdout, &buffer)
	}
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(signals)
	started := time.Now()
	code := 127
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(stderr, "ichnora: command could not start")
		update.Interrupted = true
	} else {
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		heartbeat, cancel := context.WithCancel(ctx)
		go renewExecution(heartbeat, cl, update)
	running:
		for {
			select {
			case sig := <-signals:
				_ = cmd.Process.Signal(sig)
			case <-done:
				break running
			}
		}
		cancel()
		code = cmd.ProcessState.ExitCode()
		if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
			update.Interrupted = true
		}
		update.Exit = &code
		if structured {
			update.Report = buffer.report(profile)
		}
	}
	update.Action = "finish"
	update.Duration = time.Since(started).Milliseconds()
	for attempt := 0; attempt < 3; attempt++ {
		_, problem = cl.Call(ctx, "track", update)
		if problem == nil {
			return code
		}
		if attempt == 2 || ctx.Err() != nil || problem.Code != contract.CodeBusy && problem.Code != contract.CodeUnavailable {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
	fmt.Fprintln(stderr, "ichnora: completion unconfirmed for", update.ID, problem)
	return code
}

func renewExecution(ctx context.Context, cl server.Client, req contract.TrackRequest) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := cl.Call(ctx, "track", req); err != nil && err.Code == contract.CodeConflict {
				return
			}
		}
	}
}
