// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	accesssvc "github.com/linuxfoundation/lfx-v2-access-check/gen/access_svc"
	accesssvcsvr "github.com/linuxfoundation/lfx-v2-access-check/gen/http/access_svc/server"
	"github.com/linuxfoundation/lfx-v2-access-check/internal/domain/contracts"
	"github.com/linuxfoundation/lfx-v2-access-check/internal/service"
	"github.com/linuxfoundation/lfx-v2-access-check/pkg/constants"
	goahttp "goa.design/goa/v3/http"
)

func newLookupGrantsTestServer(t *testing.T, messagingRepo *ConfigurableMessagingRepository) *httptest.Server {
	t.Helper()

	authRepo := &ConfigurableAuthRepository{
		ValidateTokenFunc: func(_ context.Context, token string) (*contracts.HeimdallClaims, error) {
			switch token {
			case "lookup-token":
				return &contracts.HeimdallClaims{
					Principal: "client-id@clients",
					Scope:     "access:api " + constants.LookupGrantsScope + " profile",
				}, nil
			case "no-scope-token":
				return &contracts.HeimdallClaims{Principal: "client-id@clients"}, nil
			case "unrelated-scope-token":
				return &contracts.HeimdallClaims{Principal: "client-id@clients", Scope: "access:api"}, nil
			default:
				return nil, errors.New("unauthorized")
			}
		},
	}
	accessService := service.NewAccessService(authRepo, service.NewAccessCheckClient(messagingRepo))
	endpoints := accesssvc.NewEndpoints(accessService)
	mux := goahttp.NewMuxer()
	svr := accesssvcsvr.New(
		endpoints,
		mux,
		goahttp.RequestDecoder,
		goahttp.ResponseEncoder,
		func(_ context.Context, _ http.ResponseWriter, err error) {
			t.Logf("Error handler called: %v", err)
		},
		nil, nil, nil, nil, nil,
	)
	accesssvcsvr.Mount(mux, svr)
	return httptest.NewServer(mux)
}

func TestLookupGrantsEndpoint(t *testing.T) {
	tests := []struct {
		name           string
		url            string
		authHeader     string
		wantStatus     int
		wantNATSCalls  int
		wantUser       string
		wantObjectType string
		wantGrant      string
	}{
		{
			name:           "valid LFID username with required scope",
			url:            "/lookup-grants/alice?v=1&object_type=project",
			authHeader:     "Bearer lookup-token",
			wantStatus:     http.StatusOK,
			wantNATSCalls:  1,
			wantUser:       "user:alice",
			wantObjectType: "project",
			wantGrant:      "project:a27394a3-7a6c-4d0f-9e0f-692d8753924f#writer@user:alice",
		},
		{
			name:           "valid request with empty results",
			url:            "/lookup-grants/alice?v=1&object_type=committee",
			authHeader:     "Bearer lookup-token",
			wantStatus:     http.StatusOK,
			wantNATSCalls:  1,
			wantUser:       "user:alice",
			wantObjectType: "committee",
		},
		{
			name:       "missing authorization header",
			url:        "/lookup-grants/alice?v=1&object_type=project",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "invalid token",
			url:        "/lookup-grants/alice?v=1&object_type=project",
			authHeader: "Bearer invalid-token",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "missing required scope",
			url:        "/lookup-grants/alice?v=1&object_type=project",
			authHeader: "Bearer no-scope-token",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "unrelated scope",
			url:        "/lookup-grants/alice?v=1&object_type=project",
			authHeader: "Bearer unrelated-scope-token",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "missing version",
			url:        "/lookup-grants/alice?object_type=project",
			authHeader: "Bearer lookup-token",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "missing object type",
			url:        "/lookup-grants/alice?v=1",
			authHeader: "Bearer lookup-token",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "invalid object type",
			url:        "/lookup-grants/alice?v=1&object_type=Project",
			authHeader: "Bearer lookup-token",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "user prefix rejected",
			url:        "/lookup-grants/user%3Aalice?v=1&object_type=project",
			authHeader: "Bearer lookup-token",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "identity provider subject rejected",
			url:        "/lookup-grants/auth0%7Calice?v=1&object_type=project",
			authHeader: "Bearer lookup-token",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "whitespace rejected",
			url:        "/lookup-grants/alice%20bob?v=1&object_type=project",
			authHeader: "Bearer lookup-token",
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			natsCalls := 0
			messagingRepo := &ConfigurableMessagingRepository{
				RequestFunc: func(_ context.Context, subject string, data []byte, _ time.Duration) ([]byte, error) {
					natsCalls++
					if subject != constants.ReadTuplesSubject {
						t.Errorf("unexpected NATS subject: %s", subject)
					}
					var request struct {
						User       string `json:"user"`
						ObjectType string `json:"object_type"`
					}
					if err := json.Unmarshal(data, &request); err != nil {
						t.Fatalf("failed to decode NATS request: %v", err)
					}
					if request.User != tt.wantUser {
						t.Errorf("expected NATS user %q, got %q", tt.wantUser, request.User)
					}
					if request.ObjectType != tt.wantObjectType {
						t.Errorf("expected NATS object type %q, got %q", tt.wantObjectType, request.ObjectType)
					}
					if tt.wantGrant == "" {
						return []byte(`{"results":[]}`), nil
					}
					response, err := json.Marshal(map[string][]string{"results": []string{tt.wantGrant}})
					if err != nil {
						t.Fatalf("failed to encode NATS response: %v", err)
					}
					return response, nil
				},
			}
			ts := newLookupGrantsTestServer(t, messagingRepo)
			defer ts.Close()

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+tt.url, nil)
			if err != nil {
				t.Fatalf("failed to create request: %v", err)
			}
			if tt.authHeader != "" {
				req.Header.Set("Authorization", tt.authHeader)
			}

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("failed to make request: %v", err)
			}
			defer func() {
				if err := resp.Body.Close(); err != nil {
					t.Errorf("failed to close response body: %v", err)
				}
			}()

			if resp.StatusCode != tt.wantStatus {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("expected status %d, got %d: %s", tt.wantStatus, resp.StatusCode, body)
			}
			if natsCalls != tt.wantNATSCalls {
				t.Errorf("expected %d NATS calls, got %d", tt.wantNATSCalls, natsCalls)
			}
			if tt.wantStatus == http.StatusOK {
				var response struct {
					Grants []string `json:"grants"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
					t.Fatalf("failed to decode response: %v", err)
				}
				if tt.wantGrant == "" && len(response.Grants) != 0 {
					t.Errorf("expected no grants, got %v", response.Grants)
				}
				if tt.wantGrant != "" && (len(response.Grants) != 1 || response.Grants[0] != tt.wantGrant) {
					t.Errorf("unexpected grants: %v", response.Grants)
				}
			}
		})
	}
}

func TestMyGrantsEndpointWithoutLookupScope(t *testing.T) {
	messagingRepo := &ConfigurableMessagingRepository{
		RequestFunc: func(_ context.Context, _ string, _ []byte, _ time.Duration) ([]byte, error) {
			return []byte(`{"results":[]}`), nil
		},
	}
	ts := newLookupGrantsTestServer(t, messagingRepo)
	defer ts.Close()

	req, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		ts.URL+"/my-grants?v=1&object_type=project",
		nil,
	)
	if err != nil {
		t.Fatalf("failed to create request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer no-scope-token")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("failed to make request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected existing endpoint to accept token without lookup scope, got %d", resp.StatusCode)
	}
}
