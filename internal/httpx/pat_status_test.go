package httpx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	lpkgo "github.com/lib-x/lzc-toolkit-go"
	"github.com/lib-x/lzc-toolkit-go/appstore"
	"github.com/lib-x/lzc-toolkit-go/auth"
	"github.com/wcaqrl/lazycat-action/internal/httpx"
)

func TestPATErrorCodeClientMapsHTTP200Envelopes(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{name: "40100 unauthorized", body: `{"errorCode":40100,"msg":"token expired"}`, wantStatus: http.StatusUnauthorized},
		{name: "40300 forbidden", body: `{"errorCode":40300,"msg":"no permission"}`, wantStatus: http.StatusForbidden},
		{name: "40400 not found", body: `{"errorCode":40400,"msg":"missing"}`, wantStatus: http.StatusNotFound},
		{name: "40900 conflict", body: `{"errorCode":40900,"msg":"exists"}`, wantStatus: http.StatusConflict},
		{name: "42900 rate limit", body: `{"errorCode":42900,"msg":"slow down"}`, wantStatus: http.StatusTooManyRequests},
		{name: "50200 bad gateway", body: `{"errorCode":50200,"msg":"bad gateway"}`, wantStatus: http.StatusBadGateway},
		{name: "59999 unknown 5xx", body: `{"errorCode":59999,"msg":"server error"}`, wantStatus: http.StatusInternalServerError},
		{name: "zero errorCode stays 200", body: `{"errorCode":0,"data":{"ok":true}}`, wantStatus: http.StatusOK},
		{name: "non-JSON stays 200", body: `plain text`, wantStatus: http.StatusOK},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()

			client := httpx.PATErrorCodeClient(server.Client())
			resp, err := client.Get(server.URL)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != test.wantStatus {
				t.Fatalf("status=%d want=%d", resp.StatusCode, test.wantStatus)
			}
		})
	}
}

func TestPATErrorCodeClientPreservesForbiddenThroughToolkitPATClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errorCode":40300,"msg":"no permission"}`))
	}))
	defer server.Close()

	inner := httpx.PATErrorCodeClient(server.Client())
	client, err := appstore.NewPAT(appstore.Options{
		BaseURL:    server.URL,
		HTTPClient: inner,
		Token:      auth.StaticToken("pat-token"),
	})
	if err != nil {
		t.Fatalf("NewPAT: %v", err)
	}
	_, _, err = client.WaitingReviewVersion(context.Background(), "cloud.lazycat.app.demo")
	if err == nil {
		t.Fatal("expected error")
	}
	var toolkitErr *lpkgo.Error
	if !errors.As(err, &toolkitErr) {
		t.Fatalf("expected *lpkgo.Error, got %T: %v", err, err)
	}
	if toolkitErr.StatusCode != http.StatusForbidden || toolkitErr.Code != lpkgo.CodePermissionDenied {
		t.Fatalf("toolkitErr code=%s status=%d (want %s / %d)", toolkitErr.Code, toolkitErr.StatusCode, lpkgo.CodePermissionDenied, http.StatusForbidden)
	}
}
