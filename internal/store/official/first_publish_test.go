package official_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/lib-x/lzc-toolkit-go/auth"
	"github.com/wcaqrl/lazycat-action/internal/action"
	actionbuild "github.com/wcaqrl/lazycat-action/internal/build"
	"github.com/wcaqrl/lazycat-action/internal/config"
	"github.com/wcaqrl/lazycat-action/internal/lpkcheck"
	"github.com/wcaqrl/lazycat-action/internal/pipelinestate"
	"github.com/wcaqrl/lazycat-action/internal/platform"
	"github.com/wcaqrl/lazycat-action/internal/project"
	"github.com/wcaqrl/lazycat-action/internal/publishflow"
	"github.com/wcaqrl/lazycat-action/internal/store/official"
	"github.com/wcaqrl/lazycat-action/internal/yamledit"
)

func TestFirstPublicationCreatesApplicationAfterReviewRecovery(t *testing.T) {
	path, digest := publishLPK(t)
	root := t.TempDir()
	const pkg = "cloud.lazycat.apps.publish-demo"
	created := false
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Token") != "test-token" || r.Header.Get("X-User-Token") != "" {
			t.Error("publication must use PAT authentication")
		}
		switch r.URL.Path {
		case "/sdk/v3/developer/app/check/exist":
			if r.URL.Query().Get("package") != pkg {
				t.Errorf("package query=%s", r.URL.RawQuery)
			}
			calls = append(calls, "check")
			fmt.Fprintf(w, `{"errorCode":0,"data":{"exist":%t}}`, created)
		case "/sdk/v3/developer/app/" + pkg + "/review/list":
			calls = append(calls, "review-list")
			// A missing application returns an SDK error, not an empty review list.
			fmt.Fprint(w, `{"errorCode":40400,"msg":"record not found","data":null}`)
		case "/sdk/v3/developer/app/create":
			calls = append(calls, "create")
			created = true
			fmt.Fprint(w, `{"errorCode":0,"data":{"id":42}}`)
		case "/sdk/v3/developer/app/" + pkg + "/review/waiting":
			calls = append(calls, "waiting")
			if !created {
				t.Error("application must exist before the final review guard")
			}
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"errorCode":40400,"msg":"record not found","data":null}`)
		case "/sdk/v3/developer/app/lpk/upload":
			calls = append(calls, "upload")
			fmt.Fprintf(w, `{"errorCode":0,"data":{"package":%q,"version":"1.0.0","iconPath":"/icon.png","url":"/demo.lpk","sha256":%q,"minOsVersion":"1.3.0"}}`, pkg, digest)
		case "/sdk/v3/developer/app/" + pkg + "/review/create":
			calls = append(calls, "submit")
			fmt.Fprint(w, `{"errorCode":0,"data":{"review":{"id":73,"status":0,"created_at":"2026-12-11T11:00:00+08:00"}}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	pub := official.Publisher{BaseURL: server.URL, SDK: true, HTTPClient: server.Client()}
	provider := auth.StaticToken("test-token")
	lock := pipelinestate.Lock{
		Fingerprint: "first-build", Status: "packaged", PackagedAt: time.Now().UTC(),
		Application: pipelinestate.Application{PackageID: pkg, Version: "1.0.0", LPKSHA256: digest, Changelog: "Initial release"},
	}
	cfg := config.Config{
		Version: 2, State: config.State{File: ".lazycat-action.lock.yml"},
		Update: config.Update{Strategy: config.StrategyPublish},
		Stores: config.Stores{Official: config.OfficialStore{Enabled: true, CreateIfMissing: true}},
	}
	deps := action.Dependencies{
		Host: platform.Host{OS: "linux", Arch: "amd64"}, ResultDir: filepath.Join(root, "results"),
		LoadConfig: func(string) (config.Config, error) { return cfg, nil },
		Inspect: func(context.Context, config.Project) (project.Info, error) {
			return project.Info{Root: root, PackageID: pkg, Version: "1.0.0"}, nil
		},
		SetVersion: func(string, string) (yamledit.Change, error) {
			t.Fatal("publishing a packaged artifact must not change its version")
			return yamledit.Change{}, nil
		},
		Build: func(context.Context, actionbuild.Request) (actionbuild.Result, error) {
			t.Fatal("publishing a packaged artifact must not rebuild it")
			return actionbuild.Result{}, nil
		},
		ReadState:  func(string) (pipelinestate.Lock, error) { return lock, nil },
		WriteState: func(_ string, next pipelinestate.Lock) error { lock = next; return nil },
		LookupReview: func(ctx context.Context, lookup official.ReviewLookup) (*official.Review, error) {
			return pub.FindReview(ctx, provider, lookup)
		},
		Publish: func(ctx context.Context, request publishflow.Request) (publishflow.Result, error) {
			result, err := pub.Publish(ctx, official.Request{
				Provider: provider, LPKPath: path, PackageID: pkg, Version: request.Version, SHA256: digest,
				Changelog: request.Changelog, CreateIfMissing: request.Config.Stores.Official.CreateIfMissing,
				DefaultName: "Publish Demo", GuardPendingReview: true,
			})
			return publishflow.Result{Artifact: lpkcheck.Result{Path: path, PackageID: pkg, Version: request.Version, SHA256: digest}, Official: &result}, err
		},
	}
	result, err := action.Run(t.Context(), action.Input{Operation: action.OperationPublishOfficial, Version: "1.0.0", ExpectedSHA256: digest}, deps)
	if err != nil || result.ReviewStatus != "waiting" || lock.Status != "submitted" || len(lock.Reviews) != 1 || lock.Reviews[0].ID != 73 {
		t.Fatalf("result=%#v lock=%#v calls=%v err=%v", result, lock, calls, err)
	}
	if want := []string{"check", "check", "create", "waiting", "upload", "submit"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls=%v, want %v", calls, want)
	}
}
