package upgrade

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Runner runs an external command (k3s, helm, systemctl, the release's own
// sanset binary). Exec in production; tests use a fake cluster.
type Runner interface {
	// Run runs name with args, feeding stdin when not nil, and returns
	// stdout. A command that fails returns a *CmdError.
	Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

// CmdError is a command that ran and failed, or could not start (Code -1).
type CmdError struct {
	Cmd    string
	Code   int
	Stderr string
}

func (e *CmdError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if len(msg) > 400 {
		msg = msg[:400] + "..."
	}
	if msg == "" {
		return fmt.Sprintf("%s: exit %d", e.Cmd, e.Code)
	}
	return fmt.Sprintf("%s: %s", e.Cmd, msg)
}

// ExitCode returns the exit code of a failed command, or -1.
func ExitCode(err error) int {
	var ce *CmdError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return -1
}

// ExecRunner runs real commands.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err == nil {
		return out.Bytes(), nil
	}
	short := name
	if len(args) > 0 {
		short += " " + args[0]
	}
	code := -1
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	stderr := errb.String()
	if stderr == "" {
		stderr = err.Error()
	}
	return out.Bytes(), &CmdError{Cmd: short, Code: code, Stderr: stderr}
}
