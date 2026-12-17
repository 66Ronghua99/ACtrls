package taskhub

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	defaultGateTimeoutSec = 300
	maxGateOutputBytes    = 8192
)

type GateResult struct {
	Name       string `json:"name"`
	Cmd        string `json:"cmd"`
	Passed     bool   `json:"passed"`
	Skipped    bool   `json:"skipped,omitempty"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	OutputTail string `json:"output_tail,omitempty"`
	TimedOut   bool   `json:"timed_out,omitempty"`
}

// RunCommandGates executes each pre-trusted CommandGateSpec sequentially in workDir.
// Stops at the first failure so callers receive the immediate blocking signal.
func RunCommandGates(ctx context.Context, workDir string, gates []CommandGateSpec) ([]GateResult, bool) {
	results := make([]GateResult, 0, len(gates))
	for _, g := range gates {
		res := runSingleCommandGate(ctx, workDir, g)
		results = append(results, res)
		if !res.Passed {
			return results, false
		}
	}
	return results, true
}

func runSingleCommandGate(ctx context.Context, workDir string, g CommandGateSpec) GateResult {
	timeoutSec := g.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = defaultGateTimeoutSec
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	start := time.Now()
	cmd := exec.Command("/bin/sh", "-c", g.Cmd)
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var buf tailBuffer
	buf.limit = maxGateOutputBytes
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	if err := cmd.Start(); err != nil {
		return GateResult{
			Name:       g.Name,
			Cmd:        g.Cmd,
			Passed:     false,
			ExitCode:   -1,
			DurationMs: time.Since(start).Milliseconds(),
			OutputTail: err.Error(),
		}
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitCh:
	case <-runCtx.Done():
		timedOut = errors.Is(runCtx.Err(), context.DeadlineExceeded)
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		waitErr = <-waitCh
	}

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}

	return GateResult{
		Name:       g.Name,
		Cmd:        g.Cmd,
		Passed:     waitErr == nil && !timedOut,
		ExitCode:   exitCode,
		DurationMs: time.Since(start).Milliseconds(),
		OutputTail: strings.TrimSpace(buf.String()),
		TimedOut:   timedOut,
	}
}

type tailBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (tb *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if tb.limit <= 0 {
		return tb.buf.Write(p)
	}
	if len(p) >= tb.limit {
		tb.buf.Reset()
		tb.buf.Write(p[len(p)-tb.limit:])
		return n, nil
	}
	if tb.buf.Len()+len(p) > tb.limit {
		excess := tb.buf.Len() + len(p) - tb.limit
		tb.buf.Next(excess)
	}
	tb.buf.Write(p)
	return n, nil
}

func (tb *tailBuffer) String() string {
	return tb.buf.String()
}
