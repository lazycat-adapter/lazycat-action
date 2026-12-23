package action

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	actionbuild "github.com/wcaqrl/lazycat-action/internal/build"
	lpkgo "github.com/lib-x/lzc-toolkit-go"
	"github.com/wcaqrl/lazycat-action/internal/config"
	"github.com/wcaqrl/lazycat-action/internal/lpkcheck"
	"github.com/wcaqrl/lazycat-action/internal/pipelinestate"
	"github.com/wcaqrl/lazycat-action/internal/platform"
	"github.com/wcaqrl/lazycat-action/internal/prepare"
	"github.com/wcaqrl/lazycat-action/internal/project"
	"github.com/wcaqrl/lazycat-action/internal/publishflow"
	"github.com/wcaqrl/lazycat-action/internal/source"
	"github.com/wcaqrl/lazycat-action/internal/store/official"
	"github.com/wcaqrl/lazycat-action/internal/yamledit"
)

func reviewDependencies(t *testing.T, lock *pipelinestate.Lock, candidate source.Candidate) Dependencies {
	t.Helper()
	root := t.TempDir()
	cfg := config.Config{Version: 2, Project: config.Project{Root: root}, Source: config.Source{Kind: config.SourceKindGit}, State: config.State{File: ".lazycat-action.lock.yml"}, Update: config.Update{Strategy: config.StrategyPublish}, Stores: config.Stores{Official: config.OfficialStore{Enabled: true}}}
	return Dependencies{
		Host: platform.Host{OS: "linux", Arch: "amd64"}, ResultDir: filepath.Join(root, "results"),
		LoadConfig: func(string) (config.Config, error) { return cfg, nil },
		Inspect: func(context.Context, config.Project) (project.Info, error) {
			return project.Info{Root: root, PackageID: "dev.example.app", Version: lock.Application.Version, PackageFile: filepath.Join(root, "package.yml")}, nil
		},
		SetVersion: func(string, string) (yamledit.Change, error) { return yamledit.Change{}, nil },
		Build: func(_ context.Context, r actionbuild.Request) (actionbuild.Result, error) {
			return actionbuild.Result{PackageID: "dev.example.app", Version: r.Version, Path: filepath.Join(root, "app.lpk"), SHA256: "abc", TargetPlatform: "linux/amd64"}, nil
		},
		ReadState:      func(string) (pipelinestate.Lock, error) { return *lock, nil },
		WriteState:     func(_ string, saved pipelinestate.Lock) error { *lock = saved; return nil },
		Fingerprint:    func(context.Context, config.Config, source.Candidate) (string, error) { return "changed-recipe", nil },
		DiscoverSource: func(context.Context, source.Request) (source.Candidate, error) { return candidate, nil },
		PrepareSource:  func(context.Context, prepare.Request) (prepare.Result, error) { return prepare.Result{}, nil },
	}
}

func rejectedLock() pipelinestate.Lock {
	candidate := source.Candidate{Kind: "git", Version: "1.4.2", Tag: "v1.4.2", Ref: "refs/tags/v1.4.2", Revision: "abcdef"}
	return pipelinestate.Lock{Source: candidate, Fingerprint: "old-recipe", Status: "submitted", Application: pipelinestate.Application{PackageID: "dev.example.app", Version: "1.4.2", LPKSHA256: "abc"}, Reviews: []pipelinestate.Review{{ID: 9, Source: candidate, Fingerprint: "old-recipe", ApplicationVersion: "1.4.2", Status: "rejected", Reason: "fix packaging"}}}
}

func TestNumericVendorBuildUsesSeparateIncreasingLPKVersion(t *testing.T) {
	lock := pipelinestate.Lock{Application: pipelinestate.Application{Version: "1.43.3"}}
	candidate := source.Candidate{Kind: "oci", Version: "1.43.3.10896", ApplicationVersion: "1.43.3", Tag: "1.43.3.10896-cb3ebc72d", Ref: "docker.io/plexinc/pms-docker:1.43.3.10896-cb3ebc72d", Revision: "sha256:new"}
	deps := reviewDependencies(t, &lock, candidate)
	load := deps.LoadConfig
	deps.LoadConfig = func(path string) (config.Config, error) {
		cfg, err := load(path)
		cfg.Source.Kind = config.SourceKindOCI
		cfg.Source.Select.Sort = "numeric"
		return cfg, err
	}
	result, err := Run(t.Context(), Input{Operation: OperationCheck, DryRun: true}, deps)
	if err != nil || !result.Changed || result.Version != "1.43.4" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
	lock.Source = candidate
	lock.Source.Version = "1.43.3.10900"
	if _, err := Run(t.Context(), Input{Operation: OperationCheck, DryRun: true}, deps); err == nil {
		t.Fatal("accepted numeric downgrade")
	}
	lock.Source = candidate
	lock.Source.Revision = "sha256:old"
	if _, err := Run(t.Context(), Input{Operation: OperationCheck, DryRun: true}, deps); err == nil {
		t.Fatal("accepted retagged numeric release")
	}
	lock.Source = candidate
	lock.Reviews = []pipelinestate.Review{{Source: candidate, ApplicationVersion: "1.43.4", Status: "rejected"}}
	result, err = Run(t.Context(), Input{Operation: OperationCheck, DryRun: true}, deps)
	if err != nil || result.Changed || result.Version != "1.43.4" {
		t.Fatalf("rejected result=%#v err=%v", result, err)
	}
}

func TestRejectedSourceDoesNotRebuildEvenWhenRecipeChanges(t *testing.T) {
	lock := rejectedLock()
	deps := reviewDependencies(t, &lock, lock.Source)
	deps.PrepareSource = func(context.Context, prepare.Request) (prepare.Result, error) {
		t.Fatal("must not rebuild rejected source automatically")
		return prepare.Result{}, nil
	}
	result, err := Run(t.Context(), Input{Operation: OperationCheck}, deps)
	if err != nil || result.Changed || result.LPKPath != "" || result.ReviewStatus != "rejected" || result.Version != "1.4.2" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestRejectedRetryRebuildAllocatesNewPatchAfterSubmissionFailure(t *testing.T) {
	for _, manual := range []bool{false, true} {
		lock := rejectedLock()
		lock.Status = "packaged"
		lock.Fingerprint = "changed-recipe"
		lock.Application.Version = "1.4.3"
		deps := reviewDependencies(t, &lock, lock.Source)
		result, err := Run(t.Context(), Input{Operation: OperationCheck, RetryRejected: manual}, deps)
		if err != nil || !result.Changed || result.Version != "1.4.4" {
			t.Fatalf("manual=%t result=%#v err=%v", manual, result, err)
		}
	}
}

func TestPackagedSourceRebuildNeverReusesAnAllocatedVersion(t *testing.T) {
	lock := rejectedLock()
	lock.Status, lock.Fingerprint, lock.Reviews = "packaged", "changed-recipe", nil
	lock.Application.Version, lock.Application.LPKSHA256 = "1.4.3", "old-package"
	deps := reviewDependencies(t, &lock, lock.Source)
	preparedVersion := ""
	deps.PrepareSource = func(_ context.Context, request prepare.Request) (prepare.Result, error) {
		preparedVersion = request.ApplicationVersion
		return prepare.Result{}, nil
	}
	for _, expected := range []string{"1.4.4", "1.4.5"} {
		result, err := Run(t.Context(), Input{Operation: OperationCheck}, deps)
		if err != nil || !result.Changed || result.Version != expected || preparedVersion != expected || lock.Application.Version != expected || lock.Status != "packaged" {
			t.Fatalf("expected=%s prepared=%s result=%#v lock=%#v err=%v", expected, preparedVersion, result, lock, err)
		}
	}
}

func TestUnchangedPackagedPullKeepsItsVersionWithoutRebuilding(t *testing.T) {
	lock := rejectedLock()
	lock.Status, lock.Fingerprint, lock.Reviews = "packaged", "changed-recipe", nil
	deps := reviewDependencies(t, &lock, lock.Source)
	load := deps.LoadConfig
	deps.LoadConfig = func(name string) (config.Config, error) {
		cfg, err := load(name)
		cfg.Update.Strategy = config.StrategyPull
		return cfg, err
	}
	deps.PrepareSource = func(context.Context, prepare.Request) (prepare.Result, error) {
		t.Fatal("an unchanged packaged pull must not rebuild")
		return prepare.Result{}, nil
	}
	result, err := Run(t.Context(), Input{Operation: OperationCheck}, deps)
	if err != nil || result.Changed || result.Version != "1.4.2" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestForceRebuildAllocatesNewPatchForPendingSameSource(t *testing.T) {
	lock := rejectedLock()
	lock.Reviews[0].Status = "waiting"
	deps := reviewDependencies(t, &lock, lock.Source)
	result, err := Run(t.Context(), Input{Operation: OperationCheck, ForceRebuild: true}, deps)
	if err != nil || !result.Changed || result.Version != "1.4.3" || result.LPKPath == "" || lock.Status != "packaged" {
		t.Fatalf("result=%#v lock=%#v err=%v", result, lock, err)
	}
	if len(lock.Reviews) != 1 || lock.Reviews[0].Status != "waiting" {
		t.Fatalf("force rebuild must preserve the pending review history: %#v", lock.Reviews)
	}
}

func TestRetryRejectedBumpsApplicationVersionAndPreservesHistory(t *testing.T) {
	lock := rejectedLock()
	deps := reviewDependencies(t, &lock, lock.Source)
	result, err := Run(t.Context(), Input{Operation: OperationCheck, RetryRejected: true}, deps)
	if err != nil || !result.Changed || result.Version != "1.4.3" || lock.Status != "packaged" || len(lock.Reviews) != 1 || lock.Reviews[0].Status != "rejected" || lock.PackagedAt.IsZero() {
		t.Fatalf("result=%#v lock=%#v err=%v", result, lock, err)
	}
}

func TestNewSourceCanPublishAfterPreviousRejection(t *testing.T) {
	lock := rejectedLock()
	candidate := source.Candidate{Kind: "git", Version: "1.4.4", Tag: "v1.4.4", Ref: "refs/tags/v1.4.4", Revision: "newrevision"}
	result, err := Run(t.Context(), Input{Operation: OperationCheck}, reviewDependencies(t, &lock, candidate))
	if err != nil || !result.Changed || result.Version != "1.4.4" || len(lock.Reviews) != 1 {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestRecoveryOfRejectedReviewPreventsRepeatSubmission(t *testing.T) {
	lock := rejectedLock()
	lock.Status, lock.Reviews = "packaged", nil
	lock.PackagedAt = time.Now().Add(-time.Hour)
	deps := reviewDependencies(t, &lock, lock.Source)
	deps.LookupReview = func(_ context.Context, q official.ReviewLookup) (*official.Review, error) {
		if q.Version != "1.4.2" || q.SHA256 != "abc" || q.StartedAt.IsZero() {
			t.Fatalf("lookup=%#v", q)
		}
		return &official.Review{ID: 17, Status: -1, Reason: "rejected after Git push failed", CreatedAt: lock.PackagedAt}, nil
	}
	deps.Publish = func(context.Context, publishflow.Request) (publishflow.Result, error) {
		t.Fatal("existing rejected review must not be submitted again")
		return publishflow.Result{}, nil
	}
	result, err := Run(t.Context(), Input{Operation: OperationPublishOfficial, Version: "1.4.2", ExpectedSHA256: "abc"}, deps)
	if err != nil || result.ReviewStatus != "rejected" || lock.Status != "submitted" || lock.Reviews[0].ID != 17 {
		t.Fatalf("result=%#v lock=%#v err=%v", result, lock, err)
	}
}

func TestReviewLookupFailureStopsBuild(t *testing.T) {
	lock := rejectedLock()
	lock.Reviews[0].Status = "waiting"
	deps := reviewDependencies(t, &lock, lock.Source)
	deps.LookupReview = func(context.Context, official.ReviewLookup) (*official.Review, error) {
		return nil, errors.New("network unavailable")
	}
	deps.PrepareSource = func(context.Context, prepare.Request) (prepare.Result, error) {
		t.Fatal("lookup failure must stop processing")
		return prepare.Result{}, nil
	}
	if _, err := Run(t.Context(), Input{Operation: OperationCheck}, deps); err == nil {
		t.Fatal("expected query failure")
	}
}

func TestReviewStatePollingUsesCreationTimeRatherThanLastCheck(t *testing.T) {
	lock := rejectedLock()
	record := &lock.Reviews[0]
	record.Status = "waiting"
	record.CreatedAt = time.Now().Add(-7 * 24 * time.Hour)
	record.CheckedAt = time.Now().Add(-time.Hour)
	deps := reviewDependencies(t, &lock, lock.Source)
	deps.LookupReview = func(_ context.Context, q official.ReviewLookup) (*official.Review, error) {
		if !q.CreatedAt.Equal(record.CreatedAt) || q.ID != 9 {
			t.Fatalf("query=%#v", q)
		}
		return &official.Review{ID: 9, Status: -1, Reason: "late rejection", CreatedAt: record.CreatedAt}, nil
	}
	result, err := Run(t.Context(), Input{Operation: OperationCheck}, deps)
	if err != nil || result.Changed || !result.StateChanged || result.ReviewStatus != "rejected" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestSubmissionStoresReviewMetadataAndOldRejections(t *testing.T) {
	lock := rejectedLock()
	lock.Status = "packaged"
	lock.Application.Version = "1.4.3"
	lock.Fingerprint = "new-recipe"
	lock.PackagedAt = time.Now().Add(-time.Minute)
	deps := reviewDependencies(t, &lock, lock.Source)
	deps.Publish = func(context.Context, publishflow.Request) (publishflow.Result, error) {
		return publishflow.Result{Artifact: lpkcheck.Result{PackageID: "dev.example.app", Version: "1.4.3", SHA256: "abc", TargetPlatform: "linux/amd64"}, Official: &official.Result{Published: true, Review: &official.Review{ID: 21, Status: 0, CreatedAt: time.Now().UTC()}}}, nil
	}
	result, err := Run(t.Context(), Input{Operation: OperationPublishOfficial, Version: "1.4.3", ExpectedSHA256: "abc"}, deps)
	if err != nil || result.ReviewStatus != "waiting" || len(lock.Reviews) != 2 || lock.Reviews[1].ID != 21 || lock.Reviews[1].CreatedAt.IsZero() || lock.Reviews[0].Status != "rejected" {
		t.Fatalf("result=%#v lock=%#v err=%v", result, lock, err)
	}
}

func TestMissingLegacyReviewIsNotScannedEveryDay(t *testing.T) {
	lock := rejectedLock()
	lock.Reviews = nil
	deps := reviewDependencies(t, &lock, lock.Source)
	lookups := 0
	deps.LookupReview = func(context.Context, official.ReviewLookup) (*official.Review, error) { lookups++; return nil, nil }
	for range 2 {
		result, err := Run(t.Context(), Input{Operation: OperationCheck}, deps)
		if err != nil || result.Changed {
			t.Fatalf("result=%#v err=%v", result, err)
		}
	}
	if lookups != 1 || lock.Reviews[0].Status != "untracked" {
		t.Fatalf("lookups=%d lock=%#v", lookups, lock)
	}
}

func TestForceRebuildRebuildsSubmittedSameFingerprint(t *testing.T) {
	lock := rejectedLock()
	lock.Fingerprint = "changed-recipe"
	lock.Status = "submitted"
	lock.Reviews[0].Fingerprint = "changed-recipe"
	lock.Reviews[0].Status = "approved"
	deps := reviewDependencies(t, &lock, lock.Source)
	result, err := Run(t.Context(), Input{Operation: OperationCheck, ForceRebuild: true}, deps)
	if err != nil || !result.Changed || result.Version != "1.4.3" || result.LPKPath == "" || lock.Status != "packaged" {
		t.Fatalf("result=%#v lock=%#v err=%v", result, lock, err)
	}
	if len(lock.Reviews) != 1 || lock.Reviews[0].Status != "approved" {
		t.Fatalf("force rebuild must preserve review history: %#v", lock.Reviews)
	}
}

func TestWaitingReviewPermissionDeniedAutoJoinsWhenNotCreateIfMissing(t *testing.T) {
	lock := rejectedLock()
	deps := reviewDependencies(t, &lock, lock.Source)
	calls := 0
	joins := 0
	deps.WaitingReviewVersion = func(context.Context, string) (string, bool, error) {
		calls++
		if calls == 1 {
			return "", false, &lpkgo.Error{Code: lpkgo.CodePermissionDenied, StatusCode: 403, Op: "store.waiting-review"}
		}
		return "", false, nil
	}
	deps.JoinCollaborator = func(context.Context, string) error {
		joins++
		return nil
	}
	result, err := Run(t.Context(), Input{Operation: OperationAuto, EventName: "workflow_dispatch"}, deps)
	if err != nil || calls != 2 || joins != 1 || result.OfficialReviewPending {
		t.Fatalf("result=%#v calls=%d joins=%d err=%v", result, calls, joins, err)
	}
}

func TestWaitingReviewPermissionDeniedFailsFastWhenCreateIfMissing(t *testing.T) {
	lock := rejectedLock()
	deps := reviewDependencies(t, &lock, lock.Source)
	load := deps.LoadConfig
	deps.LoadConfig = func(path string) (config.Config, error) {
		cfg, err := load(path)
		cfg.Stores.Official.CreateIfMissing = true
		return cfg, err
	}
	deps.WaitingReviewVersion = func(context.Context, string) (string, bool, error) {
		return "", false, &lpkgo.Error{Code: lpkgo.CodePermissionDenied, StatusCode: 403, Op: "store.waiting-review"}
	}
	deps.JoinCollaborator = func(context.Context, string) error {
		t.Fatal("must not auto-join collaborator when create_if_missing=true")
		return nil
	}
	_, err := Run(t.Context(), Input{Operation: OperationAuto, EventName: "workflow_dispatch"}, deps)
	var actionErr *Error
	if !errors.As(err, &actionErr) || actionErr.Code != CodeStoreAuthFailed {
		t.Fatalf("expected %s, got %v", CodeStoreAuthFailed, err)
	}
}

func TestSmokeFailureRollsBackAndFailsBuild(t *testing.T) {
	lock := rejectedLock()
	deps := reviewDependencies(t, &lock, lock.Source)
	load := deps.LoadConfig
	deps.LoadConfig = func(path string) (config.Config, error) {
		cfg, err := load(path)
		cfg.Build.Smoke = config.Smoke{Enabled: true, Command: "bash scripts/smoke.sh", Timeout: time.Minute}
		return cfg, err
	}
	rolledBack := false
	deps.SetVersion = func(_ string, version string) (yamledit.Change, error) {
		if version == "1.4.2" {
			rolledBack = true
		}
		return yamledit.Change{Changed: true, Old: "1.4.2", New: version}, nil
	}
	deps.RunSmoke = func(context.Context, actionbuild.SmokeRequest) error {
		return errors.New("smoke boom")
	}
	_, err := Run(t.Context(), Input{Operation: OperationCheck, ForceRebuild: true}, deps)
	var actionErr *Error
	if !errors.As(err, &actionErr) || actionErr.Code != CodeBuildFailed || !rolledBack {
		t.Fatalf("err=%v rolledBack=%t", err, rolledBack)
	}
}

func TestCompatCheckWarnStrictOff(t *testing.T) {
	for _, mode := range []string{"warn", "strict", "off"} {
		t.Run(mode, func(t *testing.T) {
			lock := rejectedLock()
			deps := reviewDependencies(t, &lock, lock.Source)
			load := deps.LoadConfig
			deps.LoadConfig = func(path string) (config.Config, error) {
				cfg, err := load(path)
				cfg.Build.CompatCheck = mode
				return cfg, err
			}
			deps.CheckCompat = func(context.Context, string, string, string, string) ([]lpkgo.Warning, error) {
				return []lpkgo.Warning{{Code: "COMPAT_SUBDOMAIN_CHANGED", Message: "subdomain changed"}}, nil
			}
			result, err := Run(t.Context(), Input{Operation: OperationCheck, ForceRebuild: true}, deps)
			switch mode {
			case "warn":
				if err != nil || len(result.Warnings) != 1 || result.Warnings[0].Code != "COMPAT_SUBDOMAIN_CHANGED" {
					t.Fatalf("result=%#v err=%v", result, err)
				}
			case "strict":
				var actionErr *Error
				if !errors.As(err, &actionErr) || actionErr.Code != CodeLPKInvalid {
					t.Fatalf("expected %s, got %v", CodeLPKInvalid, err)
				}
			case "off":
				if err != nil || len(result.Warnings) != 0 {
					t.Fatalf("result=%#v err=%v", result, err)
				}
			}
		})
	}
}
