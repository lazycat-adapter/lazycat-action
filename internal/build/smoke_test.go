package build

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestRunSmokeScrubsSecretsAndExportsMetadata(t *testing.T) {
	t.Setenv("LZC_API_TOKEN", "super-secret-token")
	t.Setenv("GITHUB_TOKEN", "gh-secret-token")
	t.Setenv("LAZYCAT_AUTH_CUSTOM", "auth-secret")
	t.Setenv("SAFE_VAR", "visible")

	var stdout bytes.Buffer
	err := RunSmoke(context.Background(), SmokeRequest{
		ProjectRoot:    t.TempDir(),
		Command:        `printf "%s|%s|%s|%s|%s|%s|%s" "${LZC_API_TOKEN:-}" "${GITHUB_TOKEN:-}" "${LAZYCAT_AUTH_CUSTOM:-}" "${SAFE_VAR:-}" "${LAZYCAT_PACKAGE_ID}" "${LAZYCAT_VERSION}" "${LAZYCAT_LPK_PATH}"`,
		Timeout:        15 * time.Second,
		LPKPath:        "/tmp/demo.lpk",
		PackageID:      "cloud.lazycat.app.demo",
		Version:        "1.2.3",
		TargetPlatform: "linux/amd64",
		Stdout:         &stdout,
		Stderr:         &stdout,
	})
	if err != nil {
		t.Fatalf("RunSmoke: %v output=%s", err, stdout.String())
	}
	got := stdout.String()
	want := "|||visible|cloud.lazycat.app.demo|1.2.3|/tmp/demo.lpk"
	if got != want {
		t.Fatalf("output=%q want=%q", got, want)
	}
}

func TestRunSmokeReturnsErrorOnFailure(t *testing.T) {
	var stderr bytes.Buffer
	err := RunSmoke(context.Background(), SmokeRequest{
		ProjectRoot: t.TempDir(),
		Command:     "echo boom >&2; exit 2",
		Timeout:     15 * time.Second,
		Stderr:      &stderr,
	})
	if err == nil || !strings.Contains(err.Error(), "smoke test command failed") {
		t.Fatalf("err=%v stderr=%s", err, stderr.String())
	}
}
