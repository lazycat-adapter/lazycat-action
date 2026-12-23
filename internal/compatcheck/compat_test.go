package compatcheck_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/wcaqrl/lazycat-action/internal/compatcheck"
)

func TestCompareCleanUpgradeHasNoFindings(t *testing.T) {
	base := compatcheck.Snapshot{
		PackageID:        "cloud.lazycat.app.demo",
		Subdomain:        "demo",
		MultiInstance:    false,
		ApplicationUser:  "1000:1000",
		ApplicationBinds: []string{"/lzcapp/var/data:/data"},
		Services: map[string]compatcheck.ServiceSnapshot{
			"db": {User: "999:999", Binds: []string{"/lzcapp/var/db:/var/lib/postgresql/data"}},
		},
		DeployParams: map[string]compatcheck.DeployParamSnapshot{
			"APP_KEY": {Type: "string", Optional: false, HasDefault: false},
		},
	}
	cur := base
	cur.DeployParams = map[string]compatcheck.DeployParamSnapshot{
		"APP_KEY":  {Type: "string", Optional: false, HasDefault: false},
		"LOG_MODE": {Type: "string", Optional: true, HasDefault: false},
	}
	if findings := compatcheck.Compare(base, cur); len(findings) != 0 {
		t.Fatalf("expected no findings, got %#v", findings)
	}
}

func TestCompareDetectsAllSixBreakingRules(t *testing.T) {
	base := compatcheck.Snapshot{
		PackageID:        "cloud.lazycat.app.demo",
		Subdomain:        "demo",
		MultiInstance:    false,
		ApplicationUser:  "1000:1000",
		ApplicationBinds: []string{"/lzcapp/var/data:/data"},
		Services: map[string]compatcheck.ServiceSnapshot{
			"db": {User: "999:999", Binds: []string{"/lzcapp/var/db:/db"}},
		},
		DeployParams: map[string]compatcheck.DeployParamSnapshot{
			"OLD_KEY":  {Type: "string"},
			"PORT_NUM": {Type: "string"},
		},
	}
	cur := compatcheck.Snapshot{
		PackageID:        "cloud.lazycat.app.demo2",
		Subdomain:        "demo2",
		MultiInstance:    true,
		ApplicationUser:  "0:0",
		ApplicationBinds: []string{"/lzcapp/var/data2:/data"},
		Services: map[string]compatcheck.ServiceSnapshot{
			"db": {User: "1000:1000", Binds: []string{"/lzcapp/var/db:/db"}},
		},
		DeployParams: map[string]compatcheck.DeployParamSnapshot{
			"PORT_NUM": {Type: "number"},
			"NEW_REQ":  {Type: "string", Optional: false, HasDefault: false},
		},
	}
	findings := compatcheck.Compare(base, cur)
	var codes []string
	for _, f := range findings {
		codes = append(codes, f.Code)
	}
	for _, want := range []string{
		"COMPAT_PACKAGE_CHANGED",
		"COMPAT_SUBDOMAIN_CHANGED",
		"COMPAT_MULTI_INSTANCE_CHANGED",
		"COMPAT_USER_CHANGED",
		"COMPAT_BIND_CHANGED",
		"COMPAT_DEPLOY_PARAM_REMOVED",
		"COMPAT_DEPLOY_PARAM_TYPE_CHANGED",
		"COMPAT_DEPLOY_PARAM_REQUIRED_ADDED",
	} {
		if !slices.Contains(codes, want) {
			t.Fatalf("missing finding %q in %v", want, codes)
		}
	}
}

func TestCheckProjectNoGitRepoReturnsNil(t *testing.T) {
	findings, err := compatcheck.CheckProject(context.Background(), t.TempDir(), "", "lzc-manifest.yml", "package.yml")
	if err != nil || len(findings) != 0 {
		t.Fatalf("findings=%#v err=%v", findings, err)
	}
}

func TestCheckProjectComparesAgainstPreviousTag(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v failed: %v\n%s", args, err, out)
		}
	}
	run("git", "init")
	if err := os.WriteFile(filepath.Join(dir, "package.yml"), []byte("package: cloud.lazycat.app.demo\nversion: 1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lzc-manifest.yml"), []byte("application:\n  subdomain: demo\n  binds:\n    - /lzcapp/var/data:/data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("git", "add", ".")
	run("git", "commit", "-m", "v1")
	run("git", "tag", "v1.0.0")

	if err := os.WriteFile(filepath.Join(dir, "lzc-manifest.yml"), []byte("application:\n  subdomain: demo-renamed\n  binds:\n    - /lzcapp/var/data:/data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("git", "add", ".")
	run("git", "commit", "-m", "v2")

	findings, err := compatcheck.CheckProject(context.Background(), dir, "", "lzc-manifest.yml", "package.yml")
	if err != nil {
		t.Fatalf("CheckProject: %v", err)
	}
	if len(findings) != 1 || findings[0].Code != "COMPAT_SUBDOMAIN_CHANGED" {
		t.Fatalf("findings=%#v", findings)
	}
}
