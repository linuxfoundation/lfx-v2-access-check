// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Package service provides the core business logic services for access control.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	accesssvc "github.com/linuxfoundation/lfx-v2-access-check/gen/access_svc"
	"github.com/linuxfoundation/lfx-v2-access-check/internal/domain/contracts"
	"github.com/linuxfoundation/lfx-v2-access-check/pkg/constants"
	"goa.design/goa/v3/security"
)

// AccessService is a thin Goa adapter: it validates JWT tokens, delegates all
// NATS protocol work to an AccessChecker, and maps domain errors to Goa HTTP
// error types. It owns no message-encoding logic.
type AccessService struct {
	authRepo contracts.AuthRepository
	client   contracts.AccessChecker
}

// NewAccessService creates a new AccessService.
// client is the domain-level AccessChecker (typically *AccessCheckClient in
// production, or a mock in tests).
//
// Typed-nil pointers (e.g. (*AccessCheckClient)(nil) assigned to the interface)
// are normalised to an untyped nil so that the Readyz nil guard works correctly
// regardless of how callers express "no client".
func NewAccessService(authRepo contracts.AuthRepository, client contracts.AccessChecker) *AccessService {
	if client != nil {
		rv := reflect.ValueOf(client)
		switch rv.Kind() {
		case reflect.Pointer, reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice:
			if rv.IsNil() {
				client = nil
			}
		}
	}
	return &AccessService{
		authRepo: authRepo,
		client:   client,
	}
}

// Verify interface compliance at compile time.
var (
	_ accesssvc.Service = (*AccessService)(nil)
	_ accesssvc.Auther  = (*AccessService)(nil)
)

// ===== Package-level helpers =====

// claimsFromContext extracts HeimdallClaims injected by JWTAuth.
func claimsFromContext(ctx context.Context) (*contracts.HeimdallClaims, bool) {
	claims, ok := ctx.Value(constants.ClaimsContextKey).(*contracts.HeimdallClaims)
	return claims, ok
}

// requireAPIVersion returns a non-nil error when version does not match the
// single supported API version. Callers wrap the result in accesssvc.MakeBadRequest.
func requireAPIVersion(version string) error {
	if version != constants.SupportedAPIVersion {
		return fmt.Errorf("%s: %s", constants.ErrMsgUnsupportedAPIVersion, version)
	}
	return nil
}

// validateRequest is the shared handler preamble: it extracts claims from the
// context and validates the API version. Both steps are identical across every
// endpoint, so they live here once instead of being copied into each handler.
// Handler-specific guards (e.g. the MyGrants principal-empty check) run after
// this call returns successfully.
func validateRequest(ctx context.Context, version string) (*contracts.HeimdallClaims, error) {
	claims, ok := claimsFromContext(ctx)
	if !ok {
		slog.ErrorContext(ctx, "Failed to get claims from context")
		return nil, accesssvc.MakeUnauthorized(constants.ErrInvalidAuthContext)
	}
	if err := requireAPIVersion(version); err != nil {
		slog.WarnContext(ctx, "Unsupported API version", "version", version)
		return nil, accesssvc.MakeBadRequest(err)
	}
	return claims, nil
}

// openfgaWhitespace is the set OpenFGA's `\s` matches (Go RE2): narrower than
// unicode.IsSpace, which would also reject vertical tab and Unicode spaces
// that OpenFGA accepts.
const openfgaWhitespace = "\t\n\f\r "

var objectTypePattern = regexp.MustCompile(constants.ObjectTypePattern)

// validateRequestItems checks every non-empty item against the
// `<type>:<id>#<relation>` grammar and OpenFGA's object and relation limits
// before buildMessage joins the items into newline-separated lines, so an item
// cannot carry extra lines or a user of its own. The length and character
// limits must not be stricter than OpenFGA's. The grammar also rejects items
// whose type or id is malformed, which OpenFGA answers as false. Empty items
// are skipped, as buildMessage skips them. Errors name the item's index, never
// its content.
func validateRequestItems(items []string) error {
	for i, item := range items {
		if item == "" {
			continue
		}
		if err := validateRequestItem(item); err != nil {
			return fmt.Errorf("invalid request item %d: %w", i, err)
		}
	}
	return nil
}

func validateRequestItem(item string) error {
	object, relation, found := strings.Cut(item, "#")
	if !found {
		return errors.New("missing #")
	}
	objectType, id, found := strings.Cut(object, ":")
	if !found {
		return errors.New("missing : between type and id")
	}
	if !objectTypePattern.MatchString(objectType) {
		return errors.New("type must be lower-case segments separated by single underscores")
	}
	if id == "" || strings.ContainsAny(id, openfgaWhitespace+"@") {
		return errors.New("id must be non-empty with no whitespace or @")
	}
	if n := utf8.RuneCountInString(object); n < 2 || n > 256 {
		return fmt.Errorf("object is %d characters, allowed 2-256", n)
	}
	if n := utf8.RuneCountInString(relation); n < 1 || n > 50 {
		return fmt.Errorf("relation is %d characters, allowed 1-50", n)
	}
	if strings.ContainsAny(relation, openfgaWhitespace+":#@") {
		return errors.New("relation contains a disallowed character")
	}
	return nil
}

// ===== GOA Authentication Interface =====

// JWTAuth implements the authorization logic for the JWT security scheme.
func (s *AccessService) JWTAuth(ctx context.Context, token string, scheme *security.JWTScheme) (context.Context, error) {
	if after, ok := strings.CutPrefix(token, constants.BearerTokenPrefix); ok {
		token = after
	}

	claims, err := s.authRepo.ValidateToken(ctx, token)
	if err != nil {
		slog.ErrorContext(ctx, "JWT validation failed", "error", err)
		if errors.Is(err, constants.ErrUnexpectedResponse) {
			return nil, accesssvc.MakeInternalServerError(constants.ErrUnexpectedResponse)
		}
		return nil, accesssvc.MakeUnauthorized(constants.ErrInvalidToken)
	}

	if err := scheme.Validate(strings.Fields(claims.Scope)); err != nil {
		slog.WarnContext(ctx, "JWT scope validation failed")
		return nil, accesssvc.MakeForbidden(err)
	}

	ctx = context.WithValue(ctx, constants.ClaimsContextKey, claims)
	slog.DebugContext(ctx, "JWT validation successful", "principal", claims.Principal)
	return ctx, nil
}

// ===== GOA Service Interface =====

// CheckAccess validates the request and delegates to AccessCheckClient.
func (s *AccessService) CheckAccess(ctx context.Context, p *accesssvc.CheckAccessPayload) (*accesssvc.CheckAccessResult, error) {
	claims, err := validateRequest(ctx, p.Version)
	if err != nil {
		return nil, err
	}

	if len(p.Requests) == 0 {
		slog.WarnContext(ctx, "Empty requests array")
		return &accesssvc.CheckAccessResult{Results: []string{}}, nil
	}

	if err := validateRequestItems(p.Requests); err != nil {
		slog.WarnContext(ctx, "Invalid access check request", "error", err)
		return nil, accesssvc.MakeBadRequest(err)
	}

	results, err := s.client.CheckAccess(ctx, claims.Principal, p.Requests)
	if err != nil {
		slog.ErrorContext(ctx, "Access check failed", "error", err, "principal", claims.Principal)
		switch {
		case errors.Is(err, constants.ErrPrincipalRequired):
			return nil, accesssvc.MakeUnauthorized(err)
		case errors.Is(err, constants.ErrUnexpectedResponse):
			return nil, accesssvc.MakeInternalServerError(constants.ErrUnexpectedResponse)
		default:
			return nil, accesssvc.MakeServiceUnavailable(constants.ErrAccessCheckFailed)
		}
	}

	slog.InfoContext(ctx, "Access check completed", "principal", claims.Principal, "requests_count", len(p.Requests))
	return &accesssvc.CheckAccessResult{Results: results}, nil
}

// MyGrants validates the request and delegates to AccessCheckClient.
func (s *AccessService) MyGrants(ctx context.Context, p *accesssvc.MyGrantsPayload) (*accesssvc.MyGrantsResult, error) {
	claims, err := validateRequest(ctx, p.Version)
	if err != nil {
		return nil, err
	}

	if err := claims.Validate(ctx); err != nil {
		return nil, accesssvc.MakeUnauthorized(err)
	}

	grants, err := s.client.ReadTuples(ctx, claims.Principal, p.ObjectType)
	if err != nil {
		slog.ErrorContext(ctx, "Reading tuples failed", "error", err, "principal", claims.Principal, "subject", constants.ReadTuplesSubject, "object_type", p.ObjectType)
		if errors.Is(err, constants.ErrUnexpectedResponse) {
			return nil, accesssvc.MakeInternalServerError(constants.ErrUnexpectedResponse)
		}
		return nil, accesssvc.MakeServiceUnavailable(constants.ErrReadingTuplesFailed)
	}

	slog.InfoContext(ctx, "My grants completed", "principal", claims.Principal, "object_type", p.ObjectType, "grants_count", len(grants))
	return &accesssvc.MyGrantsResult{Grants: grants}, nil
}

// LookupGrants validates the privileged request and delegates the tuple read to AccessCheckClient.
func (s *AccessService) LookupGrants(ctx context.Context, p *accesssvc.LookupGrantsPayload) (*accesssvc.LookupGrantsResult, error) {
	claims, err := validateRequest(ctx, p.Version)
	if err != nil {
		return nil, err
	}

	if err := claims.Validate(ctx); err != nil {
		return nil, accesssvc.MakeUnauthorized(err)
	}
	if strings.HasPrefix(p.User, constants.UserTypePrefix) {
		return nil, accesssvc.MakeBadRequest(fmt.Errorf("user must not include the %q prefix", constants.UserTypePrefix))
	}
	if strings.ContainsAny(p.User, openfgaWhitespace) {
		return nil, accesssvc.MakeBadRequest(errors.New("user must not contain whitespace"))
	}
	if strings.Contains(p.User, "|") {
		return nil, accesssvc.MakeBadRequest(errors.New("user must be an LFID username, not an identity provider subject"))
	}

	grants, err := s.client.ReadTuples(ctx, p.User, p.ObjectType)
	if err != nil {
		slog.ErrorContext(ctx, "Looking up user grants failed", "error", err, "subject", constants.ReadTuplesSubject, "object_type", p.ObjectType)
		if errors.Is(err, constants.ErrUnexpectedResponse) {
			return nil, accesssvc.MakeInternalServerError(constants.ErrUnexpectedResponse)
		}
		return nil, accesssvc.MakeServiceUnavailable(constants.ErrReadingTuplesFailed)
	}

	slog.InfoContext(ctx, "User grants lookup completed", "object_type", p.ObjectType, "grants_count", len(grants))
	return &accesssvc.LookupGrantsResult{Grants: grants}, nil
}

// Readyz checks that both messaging and auth dependencies are healthy.
func (s *AccessService) Readyz(ctx context.Context) ([]byte, error) {
	var healthIssues []string

	if s.client == nil {
		healthIssues = append(healthIssues, constants.ErrMsgMessagingRepoNotInit)
	} else if err := s.client.HealthCheck(ctx); err != nil {
		if errors.Is(err, constants.ErrMessagingRepoNotInit) {
			healthIssues = append(healthIssues, constants.ErrMsgMessagingRepoNotInit)
		} else {
			healthIssues = append(healthIssues, fmt.Sprintf("%s: %v", constants.ErrMsgNATSConnUnhealthy, err))
		}
	}

	if s.authRepo == nil {
		healthIssues = append(healthIssues, constants.ErrMsgAuthRepoNotInit)
	} else {
		if err := s.authRepo.HealthCheck(ctx); err != nil {
			healthIssues = append(healthIssues, fmt.Sprintf("auth service unhealthy: %v", err))
		}
	}

	if len(healthIssues) > 0 {
		slog.ErrorContext(ctx, "Readiness check failed", "issues", healthIssues)
		return nil, accesssvc.MakeNotReady(fmt.Errorf("%s: %v", constants.ErrMsgServiceDepsUnhealthy, healthIssues))
	}

	slog.DebugContext(ctx, "Readiness check passed - all dependencies healthy")
	return []byte(constants.HealthOKResponse), nil
}

// Livez always succeeds; as long as the process is running the service is live.
func (s *AccessService) Livez(ctx context.Context) ([]byte, error) {
	slog.DebugContext(ctx, "Liveness check requested")
	return []byte(constants.HealthOKResponse), nil
}
