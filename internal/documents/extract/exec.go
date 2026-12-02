package extract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// run — extractors._run(): внешний вызов с таймаутом; stdout при rc=0, иначе ошибка с stderr[:300].
// Kill процесса при таймауте — через CommandContext (SIGKILL) + WaitDelay, чтобы не зависнуть на пайпах.
func run(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(cctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("%s: %w", name, context.DeadlineExceeded)
		}
		if errors.Is(cctx.Err(), context.Canceled) {
			return "", fmt.Errorf("%s: %w", name, context.Canceled)
		}
		msg := stderr.String()
		if n := len(msg); n > 300 {
			msg = msg[:300]
		}
		return "", fmt.Errorf("%s failed: %s: %w", name, strings.TrimSpace(msg), err)
	}
	return stdout.String(), nil
}
