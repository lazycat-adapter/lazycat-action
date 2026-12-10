package official_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lib-x/lzc-toolkit-go/auth"
	"github.com/wcaqrl/lazycat-action/internal/store/official"
)

func TestSDKPublisherJoinsCollaboratorOnlyWhenNeitherCreatorNorMember(t *testing.T) {
	path, digest := publishLPK(t)
	isMember := false
	joinCalls := 0
	reviews := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Token") != "pat-token" {
			http.Error(w, "missing api token", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/sdk/v3/developer/app/check/exist":
			_, _ = w.Write([]byte(`{"errorCode":0,"data":{"exist":true}}`))
		case "/sdk/v3/developer/app/lpk/upload":
			_, _ = fmt.Fprintf(w, `{"errorCode":0,"data":{"package":"cloud.lazycat.apps.publish-demo","version":"1.0.0","iconPath":"/icon.png","url":"/demo.lpk","sha256":"%s","unsupportedPlatforms":[],"minOsVersion":"1.3.0","lpkSize":123,"imageSize":0}}`, digest)
		case "/sdk/v3/developer/app/cloud.lazycat.apps.publish-demo/review/waiting":
			if !isMember {
				http.Error(w, `{"message":"not creator or collaborator"}`, http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errorCode":40400,"msg":"not found"}`))
		case "/sdk/v3/developer/app/cloud.lazycat.apps.publish-demo/collaborator/create":
			joinCalls++
			isMember = true
			_, _ = w.Write([]byte(`{"errorCode":0,"data":{"id":42,"package":"cloud.lazycat.apps.publish-demo"}}`))
		case "/sdk/v3/developer/app/cloud.lazycat.apps.publish-demo/review/create":
			if !isMember {
				http.Error(w, `{"message":"not creator or collaborator"}`, http.StatusForbidden)
				return
			}
			reviews++
			_, _ = w.Write([]byte(`{"errorCode":0,"data":{"review":{"id":888}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	pub := official.Publisher{BaseURL: server.URL, SDK: true, HTTPClient: server.Client()}
	res, err := pub.Publish(context.Background(), official.Request{
		Provider: auth.StaticToken("pat-token"),
		LPKPath: path, PackageID: "cloud.lazycat.apps.publish-demo",
		Version: "1.0.0", SHA256: digest, Changelog: "Update release",
		Locales: []string{"zh", "en"}, GuardPendingReview: true,
	})
	if err != nil || !res.Published || joinCalls != 1 || reviews != 1 {
		t.Fatalf("expected collaborator join once then review pass, res=%+v joinCalls=%d reviews=%d err=%v", res, joinCalls, reviews, err)
	}

	// Second publish when already a collaborator must NOT call collaborator/create again.
	res, err = pub.Publish(context.Background(), official.Request{
		Provider: auth.StaticToken("pat-token"),
		LPKPath: path, PackageID: "cloud.lazycat.apps.publish-demo",
		Version: "1.0.0", SHA256: digest, Changelog: "Update release 2",
		Locales: []string{"zh", "en"}, GuardPendingReview: true,
	})
	if err != nil || !res.Published || joinCalls != 1 || reviews != 2 {
		t.Fatalf("unexpected collaborator re-join when already member: joinCalls=%d reviews=%d err=%v", joinCalls, reviews, err)
	}
}
