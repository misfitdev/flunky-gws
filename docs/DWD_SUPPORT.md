# Workspace domain-wide delegation

Set `FLOCI_GWS_AUTH_MODE=enforcing` to exercise service-account delegation against floci-gws. The default Compose configuration uses `local` mode. The enforcing issuer and grants belong to floci-gws and run without floci-gcp. The issuer models one Workspace organization using disposable users and test service accounts.

## Start a standalone instance

```sh
export FLOCI_GWS_AUTH_MODE=enforcing
export FLOCI_GWS_DWD_TOKEN_URL=http://127.0.0.1:4590/token
export FLOCI_GWS_DWD_ADMIN_TOKEN="$(openssl rand -hex 32)"
just dev
```

Set the token URL to the exact audience your app puts in its JWT, including the port and `/token` path. Most clients default the audience to the URL they call. In Docker-only use, both can be `http://floci-gws:4590/token`. The admin token is a separate credential for emulator control operations. Use at least 24 non-whitespace characters. Compose publishes Workspace to host loopback. Keep fixture routes and local signing credentials on trusted test networks.

The admin token goes in `Authorization: Bearer <admin token>` for the control routes below. It cannot call a Workspace API.

| Method and path | Behavior |
| --- | --- |
| `POST /_floci/fixtures/dwd/admins` | Seed a Directory administrator with a Directory User create request. Supply an address in the configured domain, a name, and a test password. |
| `PUT /_floci/dwd/grants/{clientId}` | Create or replace a service-account grant. See the JSON fields below. |
| `GET /_floci/dwd/grants/{clientId}` | Read the installed scope list, service account, key ID, and public verification key. |
| `DELETE /_floci/dwd/grants/{clientId}` | Remove the grant and invalidate its outstanding tokens before returning. |
| `/_floci/state` and `/_floci/fixtures/*` | Require the admin token in enforcing mode, including OIDC client registration. |

This example seeds an administrator in the default `example.test` organization and installs a public key and grant for a fictitious service account.

```sh
curl --fail-with-body http://127.0.0.1:4590/_floci/fixtures/dwd/admins \
  -H "Authorization: Bearer $FLOCI_GWS_DWD_ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  --data '{"primaryEmail":"admin@example.test","name":{"givenName":"Test","familyName":"Admin"},"password":"local-test-password"}'

key_dir="$(mktemp -d)"
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$key_dir/key.pem"
openssl pkey -in "$key_dir/key.pem" -pubout -out "$key_dir/public.pem"
jq -n --rawfile key "$key_dir/public.pem" '{
  service_account: "local-dwd@example-project.iam.gserviceaccount.com",
  public_key_pem: $key,
  scopes: ["https://www.googleapis.com/auth/admin.directory.group.readonly"]
}' | curl --fail-with-body -X PUT http://127.0.0.1:4590/_floci/dwd/grants/100000000000000000001 \
  -H "Authorization: Bearer $FLOCI_GWS_DWD_ADMIN_TOKEN" \
  -H 'Content-Type: application/json' --data-binary @-
```

The numeric path ID models the service account's OAuth client ID. Each service-account email maps to one client ID. The grant trusts a PKIX PEM RSA public key. Set `key_id` if the JWT client includes a `kid` header. The private key stays with the calling app. It is never sent to floci-gws.

Use a standard service-account client such as Go's `golang.org/x/oauth2/jwt.Config`. Set `Email` to the granted service account, `PrivateKey` to its test key, `Subject` to the Workspace user's primary email, `Scopes` to the requested scopes, and `TokenURL` to `FLOCI_GWS_DWD_TOKEN_URL`. Supply the resulting token source and the emulator endpoint to the Google Workspace API client. Keep OIDC sign-in credentials and floci-gcp credentials separate. With both OIDC and DWD enabled, `POST /token` selects the flow by `grant_type`.

## JWT and token behavior

The token endpoint accepts form-encoded `urn:ietf:params:oauth:grant-type:jwt-bearer`. It verifies the RS256 signature with the grant's key, checks the registered service account and the local audience, and requires a valid `iat`, `exp`, and `sub`. Assertions may span at most one hour, with up to 30 seconds of future skew on `iat`. If present, `nbf` must have elapsed. The requested scopes must be supported and granted. The subject must be an active, non-guest Directory user in the configured organization. The exchange uses the primary email rather than an alias or Directory ID.

The response contains an opaque bearer and its one-hour lifetime. On each request floci-gws verifies the bearer from its issuing process, resolves the current subject by immutable Directory ID, confirms the subject is still active and has the same primary address, and checks the current role and the token's scopes. A revoked or materially changed grant invalidates all its outstanding tokens. Repeating an equivalent grant PUT leaves the tokens usable. Access tokens live only in memory. A restart clears them, while SQLite preserves grants independently of the portable Workspace snapshot. Memory mode clears grants too.

The emulator caps active tokens at 512 per grant and 4,096 total. Exchanging the same signed assertion again returns the bearer it already produced, with the remaining lifetime, so replays do not consume the grant's token quota. Once that bearer has less than a minute left, a replay issues a new bearer and the old one stays valid until it expires, so both count toward the quota; if the quota is full, the replay returns the old bearer when at least one full second remains. After revocation, a material grant change, a subject change, or expiry, the same assertion is treated as new. Suspending, archiving, or deleting the subject, or changing its primary email, invalidates every bearer issued to it. Reactivating the subject or restoring the address does not revive them; exchange a new assertion. A committed `POST /_floci/state` import also invalidates every outstanding bearer. An import that fails and rolls back leaves earlier credentials valid. When memory rollback is disabled, an import that remains applied after a failure still invalidates earlier bearers. Live Google behavior for assertion reuse and for tokens across reactivation remains unverified.

Workspace requests return HTTP 401 with a Bearer challenge for missing, invalid, revoked, or expired credentials. They return HTTP 403 for insufficient scopes or Workspace privileges. Unsupported methods remain unsupported. Settings, audit, and pending webhook delivery are unchanged by a denied mutation.

### Request ordering

The Workspace request lock covers token exchange, scope and role checks, API execution, fixture replacement, and durable commits. Grant replacement and revocation use the same lock. Directory lookups take the Directory read lock while holding the request lock. SQLite writes complete before the in-memory grant or Workspace response is published. A request admitted before a revoke can finish first. Once the revoke returns, subsequent requests using its bearer fail before the Workspace mutation or outbox code runs.

Protected uploads are authorized before their bodies are read. The server releases the lock during the bounded upload and rechecks authorization under the request lock before executing the operation.

## Workspace method and scope matrix

Scope strings in this table have the prefix `https://www.googleapis.com/auth/`. Any one listed scope meets the scope requirement for the method. Administrators are active users with Directory `isAdmin=true`. This version models organization-wide administrators and ordinary active users. It has no custom admin roles, OU-scoped privileges, group-owner exception, or per-spreadsheet Drive ACLs. Existing service handlers continue to enforce the configured organization and their resource invariants.

| API and transport | Methods | Accepted scope suffixes | Subject |
| --- | --- | --- | --- |
| Directory v1 REST | Group list/get and group alias list | `admin.directory.group`, `admin.directory.group.readonly` | Administrator |
| Directory v1 REST | Group insert/update/patch/delete and group alias insert/delete | `admin.directory.group` | Administrator |
| Directory v1 REST | Member list/get/hasMember | `admin.directory.group`, `admin.directory.group.readonly`, `admin.directory.group.member`, `admin.directory.group.member.readonly` | Administrator |
| Directory v1 REST | Member insert/update/patch/delete | `admin.directory.group`, `admin.directory.group.member` | Administrator |
| Directory v1 REST | User list/get/watch and photo get | `admin.directory.user`, `admin.directory.user.readonly` | Administrator |
| Directory v1 REST | User insert/createGuest/update/patch/delete/undelete/makeAdmin and photo update/patch/delete | `admin.directory.user` | Administrator |
| Directory v1 REST | User signOut | `admin.directory.user.security` | Administrator |
| Directory v1 REST | User alias list/watch and Directory channel stop | `admin.directory.user`, `admin.directory.user.readonly`, `admin.directory.user.alias`, `admin.directory.user.alias.readonly` | Administrator |
| Directory v1 REST | User alias insert/delete | `admin.directory.user`, `admin.directory.user.alias` | Administrator |
| Directory v1 REST | Org-unit list/get | `admin.directory.orgunit`, `admin.directory.orgunit.readonly` | Administrator |
| Directory v1 REST | Org-unit insert/update/patch/delete | `admin.directory.orgunit` | Administrator |
| Groups Settings v1 REST | Groups get/update/patch | `apps.groups.settings` | Administrator |
| Admin Reports v1 REST | Admin activity list/watch and Reports channel stop | `admin.reports.audit.readonly` | Administrator |
| Data Transfer v1 REST | Applications list/get and transfers list/get | `admin.datatransfer`, `admin.datatransfer.readonly` | Administrator |
| Data Transfer v1 REST | Transfer insert | `admin.datatransfer` | Administrator |
| Cloud Identity v1 REST | Groups lookup/get | `cloud-identity.groups`, `cloud-identity.groups.readonly` | Administrator |
| Cloud Identity v1 REST | Groups patch | `cloud-identity.groups` | Administrator |
| Sheets v4 REST | Spreadsheet get and values get | `spreadsheets`, `spreadsheets.readonly` | Active user |
| Sheets v4 REST | Spreadsheet create/batchUpdate and values update/clear | `spreadsheets` | Active user |

The policy uses each REST method's discovery scopes as a starting point. It omits `cloud-platform` alternatives and Google Drive-derived Sheets scopes, since the emulator does not model GCP IAM, Drive permissions, or per-file consent. The local token verifier trusts its own issued bearer records. A future issuer integration must supply a verified client ID, immutable Workspace subject, granted scopes, and expiration, then apply the same floci-gws method and privilege policy. The current floci-gcp bearer and the M5 OIDC token have separate trust boundaries.

Sources include the [Google service-account JWT bearer guide](https://developers.google.com/identity/protocols/oauth2/service-account), [Directory v1](https://www.googleapis.com/discovery/v1/apis/admin/directory_v1/rest), [Groups Settings v1](https://www.googleapis.com/discovery/v1/apis/groupssettings/v1/rest), [Reports v1](https://www.googleapis.com/discovery/v1/apis/admin/reports_v1/rest), [Data Transfer v1](https://www.googleapis.com/discovery/v1/apis/admin/datatransfer_v1/rest), [Cloud Identity v1](https://cloudidentity.googleapis.com/$discovery/rest?version=v1), and [Sheets v4](https://sheets.googleapis.com/$discovery/rest?version=v4) discovery documents. No live Google Workspace tenant was used for verification.

## Verification

```sh
go test -race ./internal/dwd ./internal/server
python3 scripts/dwd-e2e
python3 scripts/e2e
```

The standalone DWD gate uses a disposable SQLite volume and an official Go Directory client from the host. Docker assigns the loopback transport port. The client uses a fixed JWT audience across restart and discovers the published transport port before each stage. The gate checks a delegated write, forced restart, durable grant and group readback, rejection of the previous bearer, and immediate grant revocation. The separate joint gate exercises the default local Workspace and floci-gcp workflow.
