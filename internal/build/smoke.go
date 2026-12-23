package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

type SmokeRequest struct {
	ProjectRoot    string
	Command        string
	Timeout        time.Duration
	LPKPath        string
	PackageID      string
	Version        string
	TargetPlatform string
	Stdout         io.Writer
	Stderr         io.Writer
}

// RunSmoke executes an opt-in adapter smoke command with sensitive CI/store
// environment variables scrubbed and safe LPK metadata exposed.
func RunSmoke(ctx context.Context, req SmokeRequest) error {
	if ctx == nil {
		return errors.New("smoke test: context is required")
	}
	command := strings.TrimSpace(req.Command)
	if command == "" {
		return errors.New("smoke test: command is required")
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "bash", "-euo", "pipefail", "-c", command)
	if strings.TrimSpace(req.ProjectRoot) != "" {
		cmd.Dir = req.ProjectRoot
	}
	env := make([]string, 0, len(os.Environ())+5)
	for _, entry := range os.Environ() {
		key, _, found := strings.Cut(entry, "=")
		if !found || protectedEnvironmentKey(key) {
			continue
		}
		env = append(env, entry)
	}
	env = append(env,
		"LAZYCAT_LPK_PATH="+req.LPKPath,
		"LAZYCAT_PACKAGE_ID="+req.PackageID,
		"LAZYCAT_VERSION="+req.Version,
		"LAZYCAT_TARGET_PLATFORM="+req.TargetPlatform,
		"LAZYCAT_PROJECT_ROOT="+req.ProjectRoot,
	)
	cmd.Env = env
	if req.Stdout != nil {
		cmd.Stdout = req.Stdout
	} else {
		cmd.Stdout = os.Stdout
	}
	if req.Stderr != nil {
		cmd.Stderr = req.Stderr
	} else {
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Run(); err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("smoke test timed out after %s: %w", timeout, err)
		}
		return fmt.Errorf("smoke test command failed: %w", err)
	}
	return nil
}
