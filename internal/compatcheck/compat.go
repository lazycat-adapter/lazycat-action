package compatcheck

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lib-x/lzc-toolkit-go/lpk"
	"go.yaml.in/yaml/v3"
)

type ServiceSnapshot struct {
	User  string
	Binds []string
}

type DeployParamSnapshot struct {
	Type     string
	Optional bool
	HasDefault bool
}

type Snapshot struct {
	PackageID        string
	Subdomain        string
	MultiInstance    bool
	ApplicationUser  string
	ApplicationBinds []string
	Services         map[string]ServiceSnapshot
	DeployParams     map[string]DeployParamSnapshot
}

type Finding struct {
	Code    string
	Message string
}

// Compare compares a baseline (previously released) Snapshot with the newly
// built Snapshot and reports upgrade-compatibility risks.
func Compare(baseline, current Snapshot) []Finding {
	var findings []Finding
	add := func(code, format string, args ...any) {
		findings = append(findings, Finding{
			Code:    code,
			Message: fmt.Sprintf(format, args...),
		})
	}

	if baseline.PackageID != "" && current.PackageID != "" && baseline.PackageID != current.PackageID {
		add("COMPAT_PACKAGE_CHANGED", "package ID changed from %q to %q", baseline.PackageID, current.PackageID)
	}
	if baseline.Subdomain != "" && current.Subdomain != "" && baseline.Subdomain != current.Subdomain {
		add("COMPAT_SUBDOMAIN_CHANGED", "subdomain changed from %q to %q", baseline.Subdomain, current.Subdomain)
	}
	if baseline.MultiInstance != current.MultiInstance {
		add("COMPAT_MULTI_INSTANCE_CHANGED", "multi_instance changed from %t to %t", baseline.MultiInstance, current.MultiInstance)
	}
	if baseline.ApplicationUser != current.ApplicationUser {
		add("COMPAT_USER_CHANGED", "application user/run_as changed from %q to %q", baseline.ApplicationUser, current.ApplicationUser)
	}
	compareBinds("application", baseline.ApplicationBinds, current.ApplicationBinds, add)

	allServices := make([]string, 0, len(baseline.Services))
	for name := range baseline.Services {
		allServices = append(allServices, name)
	}
	slices.Sort(allServices)
	for _, name := range allServices {
		baseSvc := baseline.Services[name]
		curSvc, exists := current.Services[name]
		if !exists {
			if len(baseSvc.Binds) > 0 {
				add("COMPAT_BINDS_REMOVED", "service %q with binds %v was removed", name, baseSvc.Binds)
			}
			continue
		}
		if baseSvc.User != curSvc.User {
			add("COMPAT_USER_CHANGED", "service %q user/run_as changed from %q to %q", name, baseSvc.User, curSvc.User)
		}
		compareBinds("service "+name, baseSvc.Binds, curSvc.Binds, add)
	}

	// Check deploy_params changes.
	baseKeys := make([]string, 0, len(baseline.DeployParams))
	for key := range baseline.DeployParams {
		baseKeys = append(baseKeys, key)
	}
	slices.Sort(baseKeys)
	for _, key := range baseKeys {
		baseParam := baseline.DeployParams[key]
		curParam, exists := current.DeployParams[key]
		if !exists {
			add("COMPAT_DEPLOY_PARAM_REMOVED", "deploy param %q was removed", key)
			continue
		}
		if baseParam.Type != curParam.Type {
			add("COMPAT_DEPLOY_PARAM_TYPE_CHANGED", "deploy param %q type changed from %q to %q", key, baseParam.Type, curParam.Type)
		}
	}

	curKeys := make([]string, 0, len(current.DeployParams))
	for key := range current.DeployParams {
		curKeys = append(curKeys, key)
	}
	slices.Sort(curKeys)
	for _, key := range curKeys {
		if _, exists := baseline.DeployParams[key]; exists {
			continue
		}
		curParam := current.DeployParams[key]
		if !curParam.Optional && !curParam.HasDefault {
			add("COMPAT_DEPLOY_PARAM_REQUIRED_ADDED", "new required deploy param %q was added without a default value", key)
		}
	}

	return findings
}

func compareBinds(scope string, baseBinds, curBinds []string, add func(string, string, ...any)) {
	curSet := make(map[string]struct{}, len(curBinds))
	for _, b := range curBinds {
		curSet[b] = struct{}{}
	}
	for _, b := range baseBinds {
		if _, ok := curSet[b]; !ok {
			add("COMPAT_BIND_CHANGED", "%s bind %q was removed or changed", scope, b)
		}
	}
}

// CheckProject compares the built LPK (and optional lzc-deploy-params.yml)
// against the previous git release tag (or HEAD if no prior tag exists).
// Returns nil, nil when no baseline is available.
func CheckProject(ctx context.Context, projectRoot, builtLPKPath, manifestRel, packageRel string) ([]Finding, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(projectRoot) == "" {
		return nil, nil
	}
	baselineRef := findBaselineRef(ctx, projectRoot)
	if baselineRef == "" {
		return nil, nil
	}

	if strings.TrimSpace(manifestRel) == "" {
		manifestRel = "lzc-manifest.yml"
	}
	if strings.TrimSpace(packageRel) == "" {
		packageRel = "package.yml"
	}

	baseline, ok := loadGitSnapshot(ctx, projectRoot, baselineRef, manifestRel, packageRel)
	if !ok {
		return nil, nil
	}

	current, ok := loadCurrentSnapshot(ctx, projectRoot, builtLPKPath, manifestRel, packageRel)
	if !ok {
		return nil, nil
	}

	return Compare(baseline, current), nil
}

func findBaselineRef(ctx context.Context, projectRoot string) string {
	if _, err := gitOutput(ctx, projectRoot, "rev-parse", "--is-inside-work-tree"); err != nil {
		return ""
	}
	headSHA, headErr := gitOutput(ctx, projectRoot, "rev-parse", "HEAD")
	if headErr != nil {
		return ""
	}
	headSHA = strings.TrimSpace(headSHA)

	tagsOut, err := gitOutput(ctx, projectRoot, "tag", "--list", "v*", "--sort=-v:refname")
	if err == nil {
		for _, line := range strings.Split(tagsOut, "\n") {
			tag := strings.TrimSpace(line)
			if tag == "" {
				continue
			}
			tagSHA, revErr := gitOutput(ctx, projectRoot, "rev-list", "-n", "1", tag)
			if revErr != nil {
				continue
			}
			if strings.TrimSpace(tagSHA) != headSHA {
				return tag
			}
		}
	}
	return "HEAD"
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func loadGitSnapshot(ctx context.Context, projectRoot, ref, manifestRel, packageRel string) (Snapshot, bool) {
	manifestData, manifestErr := gitShowFile(ctx, projectRoot, ref, manifestRel)
	packageData, packageErr := gitShowFile(ctx, projectRoot, ref, packageRel)
	if manifestErr != nil && packageErr != nil {
		return Snapshot{}, false
	}
	paramsData, _ := gitShowFile(ctx, projectRoot, ref, "lzc-deploy-params.yml")
	return parseSnapshot(packageData, manifestData, paramsData), true
}

func gitShowFile(ctx context.Context, dir, ref, relPath string) ([]byte, error) {
	slashPath := filepath.ToSlash(filepath.Clean(relPath))
	cmd := exec.CommandContext(ctx, "git", "show", ref+":"+slashPath)
	cmd.Dir = dir
	return cmd.Output()
}

func loadCurrentSnapshot(ctx context.Context, projectRoot, builtLPKPath, manifestRel, packageRel string) (Snapshot, bool) {
	var packageData, manifestData, paramsData []byte
	if strings.TrimSpace(builtLPKPath) != "" {
		reader, err := lpk.OpenFile(ctx, builtLPKPath)
		if err == nil {
			if doc, docErr := reader.Manifest(ctx); docErr == nil && doc != nil {
				manifestData, _ = doc.Bytes()
			}
			if doc, docErr := reader.PackageInfo(ctx); docErr == nil && doc != nil {
				packageData, _ = doc.Bytes()
			}
			if entry, entryErr := reader.OpenEntry(ctx, "lzc-deploy-params.yml"); entryErr == nil {
				paramsData, _ = io.ReadAll(io.LimitReader(entry, 1<<20))
				_ = entry.Close()
			}
			_ = reader.Close()
		}
	}
	if len(manifestData) == 0 {
		manifestData, _ = os.ReadFile(filepath.Join(projectRoot, manifestRel))
	}
	if len(packageData) == 0 {
		packageData, _ = os.ReadFile(filepath.Join(projectRoot, packageRel))
	}
	if len(paramsData) == 0 {
		paramsData, _ = os.ReadFile(filepath.Join(projectRoot, "lzc-deploy-params.yml"))
	}
	if len(manifestData) == 0 && len(packageData) == 0 {
		return Snapshot{}, false
	}
	return parseSnapshot(packageData, manifestData, paramsData), true
}

type rawPackage struct {
	Package string `yaml:"package"`
}

type rawManifest struct {
	Package       string                `yaml:"package"`
	Application   rawApplication        `yaml:"application"`
	Services      map[string]rawService `yaml:"services"`
}

type rawApplication struct {
	Subdomain     string   `yaml:"subdomain"`
	MultiInstance bool     `yaml:"multi_instance"`
	User          string   `yaml:"user"`
	RunAs         string   `yaml:"run_as"`
	Binds         []string `yaml:"binds"`
}

type rawService struct {
	User  string   `yaml:"user"`
	RunAs string   `yaml:"run_as"`
	Binds []string `yaml:"binds"`
}

type rawDeployParams struct {
	Params []struct {
		ID       string `yaml:"id"`
		Type     string `yaml:"type"`
		Optional bool   `yaml:"optional"`
		Default  any    `yaml:"default"`
	} `yaml:"params"`
}

func parseSnapshot(packageData, manifestData, paramsData []byte) Snapshot {
	snap := Snapshot{
		Services:     make(map[string]ServiceSnapshot),
		DeployParams: make(map[string]DeployParamSnapshot),
	}
	if len(packageData) > 0 {
		var pkg rawPackage
		if yaml.Unmarshal(packageData, &pkg) == nil {
			snap.PackageID = strings.TrimSpace(pkg.Package)
		}
	}
	if len(manifestData) > 0 {
		var man rawManifest
		if yaml.Unmarshal(manifestData, &man) == nil {
			if snap.PackageID == "" {
				snap.PackageID = strings.TrimSpace(man.Package)
			}
			snap.Subdomain = strings.TrimSpace(man.Application.Subdomain)
			snap.MultiInstance = man.Application.MultiInstance
			snap.ApplicationUser = effectiveUser(man.Application.User, man.Application.RunAs)
			snap.ApplicationBinds = normalizeBinds(man.Application.Binds)
			for name, svc := range man.Services {
				snap.Services[strings.TrimSpace(name)] = ServiceSnapshot{
					User:  effectiveUser(svc.User, svc.RunAs),
					Binds: normalizeBinds(svc.Binds),
				}
			}
		}
	}
	if len(paramsData) > 0 {
		var dp rawDeployParams
		if yaml.Unmarshal(paramsData, &dp) == nil {
			for _, p := range dp.Params {
				id := strings.TrimSpace(p.ID)
				if id == "" {
					continue
				}
				snap.DeployParams[id] = DeployParamSnapshot{
					Type:       strings.ToLower(strings.TrimSpace(p.Type)),
					Optional:   p.Optional,
					HasDefault: p.Default != nil,
				}
			}
		}
	}
	return snap
}

func effectiveUser(user, runAs string) string {
	if u := strings.TrimSpace(user); u != "" {
		return u
	}
	return strings.TrimSpace(runAs)
}

func normalizeBinds(binds []string) []string {
	out := make([]string, 0, len(binds))
	for _, b := range binds {
		if trimmed := strings.TrimSpace(b); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	slices.Sort(out)
	return out
}
