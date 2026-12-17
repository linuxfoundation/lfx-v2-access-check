// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT
package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	accesssvc "github.com/linuxfoundation/lfx-v2-access-check/gen/access_svc"
	"github.com/linuxfoundation/lfx-v2-access-check/internal/domain/contracts"
	"github.com/linuxfoundation/lfx-v2-access-check/internal/mocks"
	"github.com/linuxfoundation/lfx-v2-access-check/pkg/constants"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"
)

// contextWithClaims returns a context with HeimdallClaims pre-loaded.
func contextWithClaims(principal string) context.Context {
	claims := &contracts.HeimdallClaims{Principal: principal, Email: "test@example.com"}
	return context.WithValue(context.Background(), constants.ClaimsContextKey, claims)
}

// ===== AccessService unit tests =====

func TestNewAccessService(t *testing.T) {
	svc := NewAccessService(&mocks.MockAuthRepository{}, &mocks.MockAccessChecker{})
	if svc == nil {
		t.Fatal("NewAccessService returned nil")
	}
}

func TestJWTAuth_Success(t *testing.T) {
	authRepo := &mocks.MockAuthRepository{
		ValidateTokenFunc: func(_ context.Context, _ string) (*contracts.HeimdallClaims, error) {
			return &contracts.HeimdallClaims{Principal: "test-user", Email: "test@example.com"}, nil
		},
	}
	svc := NewAccessService(authRepo, &mocks.MockAccessChecker{})

	resultCtx, err := svc.JWTAuth(context.Background(), "Bearer valid-token", &security.JWTScheme{})
	if err != nil {
		t.Fatalf("JWTAuth failed: %v", err)
	}

	claims, ok := resultCtx.Value(constants.ClaimsContextKey).(*contracts.HeimdallClaims)
	if !ok {
		t.Fatal("Claims not found in context")
	}
	if claims.Principal != "test-user" {
		t.Errorf("expected principal 'test-user', got '%s'", claims.Principal)
	}
}

func TestJWTAuth_WithoutBearerPrefix(t *testing.T) {
	authRepo := &mocks.MockAuthRepository{
		ValidateTokenFunc: func(_ context.Context, token string) (*contracts.HeimdallClaims, error) {
			if token != "valid-token" {
				t.Errorf("expected token 'valid-token', got '%s'", token)
			}
			return &contracts.HeimdallClaims{Principal: "test-user"}, nil
		},
	}
	svc := NewAccessService(authRepo, &mocks.MockAccessChecker{})

	_, err := svc.JWTAuth(context.Background(), "valid-token", &security.JWTScheme{})
	if err != nil {
		t.Fatalf("JWTAuth failed: %v", err)
	}
}

func TestJWTAuth_Scopes(t *testing.T) {
	tests := []struct {
		name           string
		claimsScope    string
		requiredScopes []string
		wantGoaError   string
	}{
		{
			name:           "lookup grants rejects missing scope",
			claimsScope:    "",
			requiredScopes: []string{constants.LookupGrantsScope},
			wantGoaError:   "Forbidden",
		},
		{
			name:           "lookup grants rejects unrelated scope",
			claimsScope:    "access:api",
			requiredScopes: []string{constants.LookupGrantsScope},
			wantGoaError:   "Forbidden",
		},
		{
			name:           "lookup grants accepts required scope among multiple scopes",
			claimsScope:    "access:api " + constants.LookupGrantsScope + " profile",
			requiredScopes: []string{constants.LookupGrantsScope},
		},
		{
			name:           "existing route accepts token without lookup grants scope",
			claimsScope:    "access:api",
			requiredScopes: nil,
		},
		{
			name:           "existing route accepts token without scope claim",
			claimsScope:    "",
			requiredScopes: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authRepo := &mocks.MockAuthRepository{
				ValidateTokenFunc: func(_ context.Context, _ string) (*contracts.HeimdallClaims, error) {
					return &contracts.HeimdallClaims{
						Principal: "test-user",
						Scope:     tt.claimsScope,
					}, nil
				},
			}
			svc := NewAccessService(authRepo, &mocks.MockAccessChecker{})
			scheme := &security.JWTScheme{
				Scopes:         []string{constants.LookupGrantsScope},
				RequiredScopes: tt.requiredScopes,
			}

			ctx, err := svc.JWTAuth(context.Background(), "Bearer valid-token", scheme)
			if tt.wantGoaError != "" {
				if got := goaErrorName(t, err); got != tt.wantGoaError {
					t.Errorf("expected Goa error name %q, got %q", tt.wantGoaError, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("JWTAuth failed: %v", err)
			}
			if _, ok := ctx.Value(constants.ClaimsContextKey).(*contracts.HeimdallClaims); !ok {
				t.Fatal("Claims not found in context")
			}
		})
	}
}

func TestJWTAuth_InvalidToken(t *testing.T) {
	authRepo := &mocks.MockAuthRepository{
		ValidateTokenFunc: func(_ context.Context, _ string) (*contracts.HeimdallClaims, error) {
			return nil, errors.New("invalid token")
		},
	}
	svc := NewAccessService(authRepo, &mocks.MockAccessChecker{})

	_, err := svc.JWTAuth(context.Background(), "invalid-token", &security.JWTScheme{})
	if err == nil {
		t.Fatal("JWTAuth should have failed with invalid token")
	}
	t.Logf("Got expected error: %v", err)
}

func TestCheckAccess_Success(t *testing.T) {
	const wantResult = "project:a27394a3-7a6c-4d0f-9e0f-692d8753924f#auditor@user:alice\ttrue"
	checker := &mocks.MockAccessChecker{
		CheckAccessFunc: func(_ context.Context, principal string, resources []string) ([]string, error) {
			if principal != "test-user" {
				t.Errorf("unexpected principal: %s", principal)
			}
			if len(resources) != 2 {
				t.Errorf("expected 2 resources, got %d", len(resources))
			}
			return []string{wantResult}, nil
		},
	}
	svc := NewAccessService(&mocks.MockAuthRepository{}, checker)
	ctx := contextWithClaims("test-user")

	result, err := svc.CheckAccess(ctx, &accesssvc.CheckAccessPayload{
		Version:  "1",
		Requests: []string{constants.ExampleProjectAction, constants.ExampleCommitteeAction},
	})
	if err != nil {
		t.Fatalf("CheckAccess failed: %v", err)
	}
	if len(result.Results) != 1 {
		t.Errorf("expected 1 result, got %d", len(result.Results))
	}
	if result.Results[0] != wantResult {
		t.Errorf("expected %q, got %q", wantResult, result.Results[0])
	}
}

func TestCheckAccess_MissingClaims(t *testing.T) {
	svc := NewAccessService(&mocks.MockAuthRepository{}, &mocks.MockAccessChecker{})

	_, err := svc.CheckAccess(context.Background(), &accesssvc.CheckAccessPayload{
		Version:  "1",
		Requests: []string{"resource1"},
	})
	if err == nil {
		t.Fatal("CheckAccess should fail without claims in context")
	}
	t.Logf("Got expected error: %v", err)
}

func TestCheckAccess_UnsupportedVersion(t *testing.T) {
	svc := NewAccessService(&mocks.MockAuthRepository{}, &mocks.MockAccessChecker{})
	ctx := contextWithClaims("test-user")

	_, err := svc.CheckAccess(ctx, &accesssvc.CheckAccessPayload{
		Version:  "2",
		Requests: []string{"resource1"},
	})
	if err == nil {
		t.Fatal("CheckAccess should fail with unsupported version")
	}
	t.Logf("Got expected error: %v", err)
}

func TestCheckAccess_EmptyRequests(t *testing.T) {
	svc := NewAccessService(&mocks.MockAuthRepository{}, &mocks.MockAccessChecker{})
	ctx := contextWithClaims("test-user")

	result, err := svc.CheckAccess(ctx, &accesssvc.CheckAccessPayload{
		Version:  "1",
		Requests: []string{},
	})
	if err != nil {
		t.Fatalf("CheckAccess failed: %v", err)
	}
	if len(result.Results) != 0 {
		t.Errorf("expected 0 results for empty requests, got %d", len(result.Results))
	}
}

func TestCheckAccess_NATSFailure(t *testing.T) {
	checker := &mocks.MockAccessChecker{
		CheckAccessFunc: func(_ context.Context, _ string, _ []string) ([]string, error) {
			return nil, errors.New("NATS connection failed")
		},
	}
	svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

	_, err := svc.CheckAccess(contextWithClaims("test-user"), &accesssvc.CheckAccessPayload{
		Version:  "1",
		Requests: []string{constants.ExampleProjectAction},
	})
	if err == nil {
		t.Fatal("CheckAccess should fail on client error")
	}
	t.Logf("Got expected error: %v", err)
}

func TestCheckAccess_RequestItemValidation(t *testing.T) {
	const uuid = "a27394a3-7a6c-4d0f-9e0f-692d8753924f"
	object256 := "project:" + strings.Repeat("a", 248)

	tests := []struct {
		name    string
		item    string
		wantErr bool
	}{
		{name: "project item", item: "project:" + uuid + "#auditor"},
		{name: "underscore type", item: "b2b_org:" + uuid + "#writer"},
		{name: "type with digit segment", item: "v1_meeting:12345#viewer"},
		{name: "id with colon, dash, dot and pipe", item: "project:a:b-c.d|e#viewer"},
		{name: "id with vertical tab, accepted as OpenFGA does", item: "project:a\vb#viewer"},
		{name: "id with no-break space, accepted as OpenFGA does", item: "project:a\u00a0b#viewer"},
		{name: "object of exactly 256 characters", item: object256 + "#viewer"},
		{name: "object of 256 multi-byte characters", item: "project:" + strings.Repeat("é", 248) + "#viewer"},
		{name: "relation of exactly 50 characters", item: "project:p1#" + strings.Repeat("r", 50)},
		{name: "object of 257 characters", item: object256 + "a#viewer", wantErr: true},
		{name: "upper-case type", item: "Project:p1#viewer", wantErr: true},
		{name: "digit-leading type", item: "1project:p1#viewer", wantErr: true},
		{name: "no type separator", item: "project-p1#viewer", wantErr: true},
		{name: "empty id", item: "project:#viewer", wantErr: true},
		{name: "space in id", item: "project:p 1#viewer", wantErr: true},
		{name: "tab in id", item: "project:p\t1#viewer", wantErr: true},
		{name: "form feed in id", item: "project:p\f1#viewer", wantErr: true},
		{name: "carriage return in id", item: "project:p\r1#viewer", wantErr: true},
		{name: "at sign in id", item: "project:p@1#viewer", wantErr: true},
		{name: "no relation separator", item: "project:p1", wantErr: true},
		{name: "empty relation", item: "project:p1#", wantErr: true},
		{name: "relation of 51 characters", item: "project:p1#" + strings.Repeat("r", 51), wantErr: true},
		{name: "colon in relation", item: "project:p1#view:er", wantErr: true},
		{name: "hash in relation", item: "project:p1#view#er", wantErr: true},
		{name: "at sign in relation", item: "project:p1#viewer@user:x", wantErr: true},
		{name: "space in relation", item: "project:p1#view er", wantErr: true},
		{name: "newline adding a check for another user", item: "project:p1#writer@user:other\nproject:p2#viewer", wantErr: true},
		{name: "newline in id", item: "project:p1\nproject:p2#viewer", wantErr: true},
		{name: "multi-kilobyte id", item: "project:" + strings.Repeat("x", 3000) + "#viewer", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			checker := &mocks.MockAccessChecker{
				CheckAccessFunc: func(_ context.Context, _ string, _ []string) ([]string, error) {
					called = true
					return []string{}, nil
				},
			}
			svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

			_, err := svc.CheckAccess(contextWithClaims("test-user"), &accesssvc.CheckAccessPayload{
				Version:  "1",
				Requests: []string{constants.ExampleProjectAction, tt.item},
			})

			if !tt.wantErr {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !called {
					t.Fatal("expected the request to reach the access checker")
				}
				return
			}
			var goaErr *goa.ServiceError
			if !errors.As(err, &goaErr) || goaErr.Name != "BadRequest" {
				t.Fatalf("expected BadRequest, got %v", err)
			}
			if called {
				t.Fatal("a rejected request must not reach the access checker")
			}
			if strings.Contains(goaErr.Message, tt.item) {
				t.Fatal("the error must not echo the rejected item")
			}
		})
	}
}

func TestCheckAccess_EmptyItemIsSkipped(t *testing.T) {
	var got []string
	checker := &mocks.MockAccessChecker{
		CheckAccessFunc: func(_ context.Context, _ string, resources []string) ([]string, error) {
			got = resources
			return []string{}, nil
		},
	}
	svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

	_, err := svc.CheckAccess(contextWithClaims("test-user"), &accesssvc.CheckAccessPayload{
		Version:  "1",
		Requests: []string{"", constants.ExampleProjectAction},
	})
	if err != nil {
		t.Fatalf("an empty item must stay allowed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected the items to be passed through unchanged, got %d", len(got))
	}
}

func TestReadyz_Success(t *testing.T) {
	svc := NewAccessService(&mocks.MockAuthRepository{}, &mocks.MockAccessChecker{})

	result, err := svc.Readyz(context.Background())
	if err != nil {
		t.Fatalf("Readyz failed: %v", err)
	}
	if string(result) != "OK" {
		t.Errorf("expected 'OK', got '%s'", string(result))
	}
}

func TestReadyz_NilClient(t *testing.T) {
	svc := NewAccessService(&mocks.MockAuthRepository{}, nil)

	_, err := svc.Readyz(context.Background())
	if err == nil {
		t.Fatal("Readyz should fail when client is nil")
	}
	t.Logf("Got expected error: %v", err)
}

func TestReadyz_TypedNilClient(t *testing.T) {
	// A typed-nil pointer stored in the interface must be normalised at
	// construction time so that Readyz reports not-ready instead of panicking.
	var typedNil *mocks.MockAccessChecker
	svc := NewAccessService(&mocks.MockAuthRepository{}, typedNil)

	_, err := svc.Readyz(context.Background())
	if err == nil {
		t.Fatal("Readyz should fail when client is a typed-nil pointer")
	}
	t.Logf("Got expected error: %v", err)
}

func TestReadyz_ClientHealthCheckFails(t *testing.T) {
	checker := &mocks.MockAccessChecker{
		HealthCheckFunc: func(_ context.Context) error {
			return constants.ErrMessagingRepoNotInit
		},
	}
	svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

	_, err := svc.Readyz(context.Background())
	if err == nil {
		t.Fatal("Readyz should fail when client health check fails")
	}
	t.Logf("Got expected error: %v", err)
}

func TestLivez(t *testing.T) {
	svc := NewAccessService(&mocks.MockAuthRepository{}, &mocks.MockAccessChecker{})

	result, err := svc.Livez(context.Background())
	if err != nil {
		t.Fatalf("Livez failed: %v", err)
	}
	if string(result) != "OK" {
		t.Errorf("expected 'OK', got '%s'", string(result))
	}
}

func TestMyGrants_Success(t *testing.T) {
	const principal = "testuser"
	wantGrants := []string{
		"project:a27394a3-7a6c-4d0f-9e0f-692d8753924f#auditor@user:testuser",
		"project:b3c72e18-1a2b-4c3d-8e9f-123456789abc#writer@user:testuser",
	}
	checker := &mocks.MockAccessChecker{
		ReadTuplesFunc: func(_ context.Context, p string, objectType string) ([]string, error) {
			if p != principal {
				t.Errorf("unexpected principal: %s", p)
			}
			if objectType != "project" {
				t.Errorf("unexpected object type: %s", objectType)
			}
			return wantGrants, nil
		},
	}
	svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

	result, err := svc.MyGrants(contextWithClaims(principal), &accesssvc.MyGrantsPayload{
		BearerToken: "tok",
		Version:     "1",
		ObjectType:  "project",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Grants) != 2 {
		t.Errorf("expected 2 grants, got %d", len(result.Grants))
	}
}

func TestMyGrants_EmptyResults(t *testing.T) {
	checker := &mocks.MockAccessChecker{
		ReadTuplesFunc: func(_ context.Context, _ string, _ string) ([]string, error) {
			return []string{}, nil
		},
	}
	svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

	result, err := svc.MyGrants(contextWithClaims("testuser"), &accesssvc.MyGrantsPayload{
		BearerToken: "tok",
		Version:     "1",
		ObjectType:  "committee",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Grants == nil {
		t.Error("grants should not be nil")
	}
	if len(result.Grants) != 0 {
		t.Errorf("expected 0 grants, got %d", len(result.Grants))
	}
}

func TestMyGrants_UnsupportedVersion(t *testing.T) {
	svc := NewAccessService(&mocks.MockAuthRepository{}, &mocks.MockAccessChecker{})

	_, err := svc.MyGrants(contextWithClaims("testuser"), &accesssvc.MyGrantsPayload{
		BearerToken: "tok",
		Version:     "2",
		ObjectType:  "project",
	})
	if err == nil {
		t.Fatal("expected error for unsupported version, got nil")
	}
}

func TestMyGrants_MissingClaims(t *testing.T) {
	svc := NewAccessService(&mocks.MockAuthRepository{}, &mocks.MockAccessChecker{})

	_, err := svc.MyGrants(context.Background(), &accesssvc.MyGrantsPayload{
		BearerToken: "tok",
		Version:     "1",
		ObjectType:  "project",
	})
	if err == nil {
		t.Fatal("expected unauthorized error, got nil")
	}
}

func TestMyGrants_EmptyPrincipal(t *testing.T) {
	// claims present in context but Principal is empty — exercises HeimdallClaims.Validate.
	svc := NewAccessService(&mocks.MockAuthRepository{}, &mocks.MockAccessChecker{})

	_, err := svc.MyGrants(contextWithClaims(""), &accesssvc.MyGrantsPayload{
		BearerToken: "tok",
		Version:     "1",
		ObjectType:  "project",
	})
	if err == nil {
		t.Fatal("expected unauthorized error for empty principal, got nil")
	}
	goaErr, ok := err.(*goa.ServiceError)
	if !ok {
		t.Fatalf("expected *goa.ServiceError, got %T", err)
	}
	if goaErr.Name != "Unauthorized" {
		t.Errorf("expected Unauthorized error, got %q", goaErr.Name)
	}
}

func TestLookupGrants_Success(t *testing.T) {
	const username = "alice"
	wantGrants := []string{
		"project:a27394a3-7a6c-4d0f-9e0f-692d8753924f#auditor@user:alice",
		"project:b3c72e18-1a2b-4c3d-8e9f-123456789abc#writer@user:alice",
	}
	checker := &mocks.MockAccessChecker{
		ReadTuplesFunc: func(_ context.Context, user, objectType string) ([]string, error) {
			if user != username {
				t.Errorf("unexpected LFID username: %s", user)
			}
			if objectType != "project" {
				t.Errorf("unexpected object type: %s", objectType)
			}
			return wantGrants, nil
		},
	}
	svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

	result, err := svc.LookupGrants(contextWithClaims("client-id@clients"), &accesssvc.LookupGrantsPayload{
		BearerToken: "tok",
		Version:     "1",
		User:        username,
		ObjectType:  "project",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Grants) != 2 {
		t.Errorf("expected 2 grants, got %d", len(result.Grants))
	}
}

func TestLookupGrants_EmptyResults(t *testing.T) {
	checker := &mocks.MockAccessChecker{
		ReadTuplesFunc: func(_ context.Context, _ string, _ string) ([]string, error) {
			return []string{}, nil
		},
	}
	svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

	result, err := svc.LookupGrants(contextWithClaims("client-id@clients"), &accesssvc.LookupGrantsPayload{
		BearerToken: "tok",
		Version:     "1",
		User:        "alice",
		ObjectType:  "committee",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Grants == nil {
		t.Error("grants should not be nil")
	}
	if len(result.Grants) != 0 {
		t.Errorf("expected 0 grants, got %d", len(result.Grants))
	}
}

func TestLookupGrants_RequestValidation(t *testing.T) {
	tests := []struct {
		name            string
		ctx             context.Context
		payload         *accesssvc.LookupGrantsPayload
		wantGoaError    string
		wantClientCalls int
	}{
		{
			name: "unsupported version",
			ctx:  contextWithClaims("client-id@clients"),
			payload: &accesssvc.LookupGrantsPayload{
				Version:    "2",
				User:       "alice",
				ObjectType: "project",
			},
			wantGoaError: "BadRequest",
		},
		{
			name: "missing claims",
			ctx:  context.Background(),
			payload: &accesssvc.LookupGrantsPayload{
				Version:    "1",
				User:       "alice",
				ObjectType: "project",
			},
			wantGoaError: "Unauthorized",
		},
		{
			name: "empty caller principal",
			ctx:  contextWithClaims(""),
			payload: &accesssvc.LookupGrantsPayload{
				Version:    "1",
				User:       "alice",
				ObjectType: "project",
			},
			wantGoaError: "Unauthorized",
		},
		{
			name: "user prefix rejected",
			ctx:  contextWithClaims("client-id@clients"),
			payload: &accesssvc.LookupGrantsPayload{
				Version:    "1",
				User:       "user:alice",
				ObjectType: "project",
			},
			wantGoaError: "BadRequest",
		},
		{
			name: "identity provider subject rejected",
			ctx:  contextWithClaims("client-id@clients"),
			payload: &accesssvc.LookupGrantsPayload{
				Version:    "1",
				User:       "auth0|alice",
				ObjectType: "project",
			},
			wantGoaError: "BadRequest",
		},
		{
			name: "whitespace rejected",
			ctx:  contextWithClaims("client-id@clients"),
			payload: &accesssvc.LookupGrantsPayload{
				Version:    "1",
				User:       "alice bob",
				ObjectType: "project",
			},
			wantGoaError: "BadRequest",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clientCalls := 0
			checker := &mocks.MockAccessChecker{
				ReadTuplesFunc: func(_ context.Context, _ string, _ string) ([]string, error) {
					clientCalls++
					return nil, nil
				},
			}
			svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

			_, err := svc.LookupGrants(tt.ctx, tt.payload)
			if got := goaErrorName(t, err); got != tt.wantGoaError {
				t.Errorf("expected Goa error name %q, got %q", tt.wantGoaError, got)
			}
			if clientCalls != tt.wantClientCalls {
				t.Errorf("expected %d client calls, got %d", tt.wantClientCalls, clientCalls)
			}
		})
	}
}

func TestLookupGrants_ErrorMapping(t *testing.T) {
	natsErr := errors.New("NATS connection failed")

	tests := []struct {
		name        string
		clientErr   error
		wantGoaName string
	}{
		{
			name:        "unexpected response maps to internal server error",
			clientErr:   fmt.Errorf("wrap: %w", constants.ErrUnexpectedResponse),
			wantGoaName: "InternalServerError",
		},
		{
			name:        "NATS transport error maps to service unavailable",
			clientErr:   natsErr,
			wantGoaName: "ServiceUnavailable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker := &mocks.MockAccessChecker{
				ReadTuplesFunc: func(_ context.Context, _ string, _ string) ([]string, error) {
					return nil, tt.clientErr
				},
			}
			svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

			_, err := svc.LookupGrants(contextWithClaims("client-id@clients"), &accesssvc.LookupGrantsPayload{
				BearerToken: "tok",
				Version:     "1",
				User:        "alice",
				ObjectType:  "project",
			})
			if got := goaErrorName(t, err); got != tt.wantGoaName {
				t.Errorf("expected Goa error name %q, got %q", tt.wantGoaName, got)
			}
		})
	}
}

// ===== Goa error-mapping tests =====
// These tests assert the *goa.ServiceError.Name field so that regressions in
// the InternalServerError / ServiceUnavailable mapping cannot pass silently.

func goaErrorName(t *testing.T, err error) string {
	t.Helper()
	var svcErr *goa.ServiceError
	if !errors.As(err, &svcErr) {
		t.Fatalf("expected *goa.ServiceError, got %T: %v", err, err)
	}
	return svcErr.Name
}

func TestCheckAccess_ErrorMapping(t *testing.T) {
	natsErr := errors.New("NATS connection failed")

	tests := []struct {
		name        string
		clientErr   error
		wantGoaName string
	}{
		{
			name:        "ErrUnexpectedResponse → 500 InternalServerError",
			clientErr:   fmt.Errorf("wrap: %w", constants.ErrUnexpectedResponse),
			wantGoaName: "InternalServerError",
		},
		{
			name:        "NATS transport error → 503 ServiceUnavailable",
			clientErr:   natsErr,
			wantGoaName: "ServiceUnavailable",
		},
		{
			name:        "ErrPrincipalRequired → 401 Unauthorized",
			clientErr:   constants.ErrPrincipalRequired,
			wantGoaName: "Unauthorized",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			checker := &mocks.MockAccessChecker{
				CheckAccessFunc: func(_ context.Context, _ string, _ []string) ([]string, error) {
					return nil, tc.clientErr
				},
			}
			svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

			_, err := svc.CheckAccess(contextWithClaims("alice"), &accesssvc.CheckAccessPayload{
				Version:  "1",
				Requests: []string{"project:abc#viewer"},
			})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if got := goaErrorName(t, err); got != tc.wantGoaName {
				t.Errorf("expected Goa error name %q, got %q", tc.wantGoaName, got)
			}
		})
	}
}

func TestMyGrants_ErrorMapping(t *testing.T) {
	natsErr := errors.New("NATS connection failed")

	tests := []struct {
		name        string
		clientErr   error
		wantGoaName string
	}{
		{
			name:        "ErrUnexpectedResponse → 500 InternalServerError",
			clientErr:   fmt.Errorf("wrap: %w", constants.ErrUnexpectedResponse),
			wantGoaName: "InternalServerError",
		},
		{
			name:        "NATS transport error → 503 ServiceUnavailable",
			clientErr:   natsErr,
			wantGoaName: "ServiceUnavailable",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			checker := &mocks.MockAccessChecker{
				ReadTuplesFunc: func(_ context.Context, _ string, _ string) ([]string, error) {
					return nil, tc.clientErr
				},
			}
			svc := NewAccessService(&mocks.MockAuthRepository{}, checker)

			_, err := svc.MyGrants(contextWithClaims("alice"), &accesssvc.MyGrantsPayload{
				BearerToken: "tok",
				Version:     "1",
				ObjectType:  "project",
			})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if got := goaErrorName(t, err); got != tc.wantGoaName {
				t.Errorf("expected Goa error name %q, got %q", tc.wantGoaName, got)
			}
		})
	}
}
