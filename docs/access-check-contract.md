<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Access Check Contract

This is the authoritative reference for the HTTP API exposed by
`lfx-v2-access-check`. The service is a thin HTTP wrapper around
`lfx-v2-fga-sync`'s access-check request/reply subjects.

## Endpoint

### `POST /access-check`

```http
POST /access-check?v=1
Authorization: Bearer <JWT_TOKEN>
Content-Type: application/json

{
  "requests": [
    "project:a27394a3-7a6c-4d0f-9e0f-692d8753924f#auditor",
    "committee:b3c72e18-1a2b-4c3d-8e9f-123456789abc#writer"
  ]
}
```

The API version is passed as the `?v=1` query parameter, **not** in the
request body. Every entry in `requests` is a `object#relation` token. The
service appends the authenticated `@user:{principal}` suffix from the validated
Heimdall JWT before forwarding to fga-sync. Relationship-token semantics are
owned by fga-sync; this service does not define the OpenFGA model.

Each non-empty entry must have the form `<type>:<id>#<relation>`, or the whole
call fails with 400 before anything is sent to fga-sync:

- `type` matches the `/my-grants` `object_type` pattern below.
- `id` is non-empty and contains no whitespace or `@`.
- The object (`<type>:<id>`) is 2-256 characters.
- `relation` is 1-50 characters and contains no whitespace, `:`, `#`, or `@`.

Lengths count characters, not bytes, and whitespace means space, tab, line
feed, form feed, or carriage return, matching OpenFGA's own check-request
limits. The 400 message names the entry's index and the rule it broke, not the
entry. Empty entries are skipped.

## Response

```json
{
  "results": [
    "project:a27394a3-7a6c-4d0f-9e0f-692d8753924f#auditor@user:alice\ttrue",
    "committee:b3c72e18-1a2b-4c3d-8e9f-123456789abc#writer@user:alice\tfalse"
  ]
}
```

### Unordered-response caveat

**`results` order is not guaranteed.** fga-sync returns cached hits first and
fresh OpenFGA checks afterward, so callers must match on the full
`object#relation@user` prefix of each line, not by index. This is inherited
from the underlying NATS contract documented in
`lfx-v2-fga-sync/docs/fga-sync-contract.md`.

Lines are tab-delimited: `{object#relation@user}\t{true|false}`.

### `GET /my-grants`

```http
GET /my-grants?v=1&object_type=project
Authorization: Bearer <JWT_TOKEN>
```

Returns direct OpenFGA tuples for the authenticated caller and requested object
type. This is backed by `lfx.access_check.read_tuples`; inherited access through
parent resources is not expanded. `object_type` must match
`^[a-z][a-z0-9]*(_[a-z][a-z0-9]*)*$`: lower-case segments separated by single
underscores, each starting with a letter and optionally continuing with letters
or digits (for example `project`, `b2b_org`, `v1_meeting`).

```json
{
  "grants": [
    "project:a27394a3-7a6c-4d0f-9e0f-692d8753924f#writer@user:alice"
  ]
}
```

### `GET /lookup-grants/{user}`

```http
GET /lookup-grants/alice?v=1&object_type=project
Authorization: Bearer <M2M_ACCESS_TOKEN>
```

Returns direct OpenFGA tuples for the specified LFID username and object type.
It uses the same `lfx.access_check.read_tuples` request as `/my-grants`, with the
path username converted to `user:{username}` in the NATS payload. The `user:`
prefix and Auth0 subject formats such as `auth0|alice` must not be supplied by
the caller. Direct grants only are returned; inherited access from parent
resources is not expanded.

This endpoint is restricted at the gateway. Heimdall authorizes the original
M2M token's client identity as a `member` of
`team:access-check-grant-readers` and then mints an internal JWT containing the
`read:user-grants` scope. The service rejects a valid Heimdall JWT without that
scope with 403.

```json
{
  "grants": [
    "project:a27394a3-7a6c-4d0f-9e0f-692d8753924f#writer@user:alice"
  ]
}
```

## Error Mapping

| HTTP status | Cause |
| --- | --- |
| 400 Bad Request | Goa request validation failure: malformed JSON, missing required `Authorization` header, missing/unsupported `v`, empty `requests`, invalid/missing `object_type`, an invalid `lookup-grants` user path value, or a `requests` entry that does not match the `<type>:<id>#<relation>` rules above |
| 401 Unauthorized | JWT is present but expired, invalid, or fails JWKS validation |
| 403 Forbidden | A valid Heimdall JWT reaches a scope-protected route without its required scope; this endpoint currently requires `read:user-grants` |
| 500 Internal Server Error | Unexpected local or upstream response shape: auth claim type mismatch, JSON marshal/unmarshal failure, or malformed access-check reply |
| 503 Service Unavailable | NATS request/reply failure or timeout, read-tuples backend error, or readiness dependency failure |

The shared `/access-check` and `/my-grants` routes retain their authenticated `allow_all` behavior because permission decisions are returned as data. `/lookup-grants/{user}` is the scope-protected exception: Heimdall performs an `openfga_check` for the grant-reader services team and the application enforces the resulting scope as defense in depth.

The service never returns a partial-success body; either every request was
evaluated (200) or the call fails. Individual `false` results are normal
denial responses, not errors.

## Timeout Semantics

The service issues a single NATS request to either `lfx.access_check.request`
or `lfx.access_check.read_tuples` with a bounded timeout (default 15 seconds,
`DefaultNATSTimeout` in `pkg/constants/messaging.go`). On timeout the HTTP
response is 503 Service Unavailable with a log line, not a partial reply.

Callers should set their own client-side timeout above the service's request
timeout to allow the error path to propagate.

## Health Checks

- `GET /livez`: liveness probe; returns 200 if the service process is up.
- `GET /readyz`: readiness probe; returns 200 only when both NATS and the
  Heimdall JWKS endpoint are reachable.

## OpenAPI Spec

Available at `/_access-check/openapi.json`, `openapi.yaml`, `openapi3.json`,
`openapi3.yaml`.

## Upstream Contract

The underlying NATS request/reply contract (envelope, batch semantics,
direct-tuple reads, caching, model boundaries) is owned by `lfx-v2-fga-sync`.
Read:

`lfx-v2-fga-sync/docs/fga-sync-contract.md`
