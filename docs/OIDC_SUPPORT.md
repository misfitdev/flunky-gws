# Local Google OIDC sign-in support

floci-gws can serve an opt-in, Google-shaped OIDC issuer so a relying party can exercise local sign-in against modeled Workspace Directory users. The account picker selects a test identity without a password. Keep the issuer, Directory fixture endpoints, and demo client on trusted local development networks.

## Endpoints

| Method and path | Supported behavior |
| --- | --- |
| `GET /.well-known/openid-configuration` | Publishes the exact configured issuer, supported endpoints, scopes, claims, grant and response types, PKCE methods, and client authentication methods. |
| `GET /o/oauth2/v2/auth` | Authorization code flow with a Directory account picker. A `login_hint` containing a primary email or Directory ID selects the account directly. |
| `POST /o/oauth2/v2/auth` | Submits a selection or cancellation from the emulator's picker. |
| `POST /token` | Form-encoded `authorization_code` grant with `client_secret_basic` or `client_secret_post`. Returns `access_token`, `id_token`, `expires_in`, `token_type`, and `scope`. |
| `GET /oauth2/v3/certs` | Public RS256 signing key as JWKS, with a stable `kid` in SQLite mode. |
| `GET` or `POST /v1/userinfo` | Identity claims from an unexpired OIDC access token in the Authorization header. |
| `POST /_floci/fixtures/oidc/clients` | Registers a confidential test client. Returns the client ID and does not overwrite an existing registration. |

Discovery and paths follow [Google's OpenID Provider configuration](https://accounts.google.com/.well-known/openid-configuration). All local endpoint URLs are under one configurable issuer, while Google serves them across several origins.

## Configure a relying party

- Set `FLOCI_GWS_OIDC_ISSUER` to the HTTP(S) origin both the browser and the relying party can reach, without a trailing slash. An unset value disables the OIDC routes.
- Set `FLOCI_GWS_OIDC_CLIENTS` to a JSON array of objects with `client_id`, `client_secret`, and `redirect_uris`. The local registration endpoint accepts a single object with the same fields and requires the emulator admin credential when Workspace enforcement is enabled. Use test-only secrets. Environment registration takes precedence if a fixture client shares the same ID.
- Callback URIs must match exactly. HTTP callbacks are permitted on loopback and the hosts listed in `FLOCI_GWS_HTTP_CALLBACK_HOSTS`. The current callback policy also applies to previously registered clients. Removing a host makes that URI unusable on the next launch. Fragments and preexisting `code`, `error`, and `state` query parameters are rejected.
- Seed active Directory users in `FLOCI_GWS_DOMAIN` using the Directory API or the standard Workspace state fixtures. Suspended, archived, deleted, and guest accounts are excluded. Use `sub` as the account identifier and verify the `hd` claim if your application restricts Workspace domains.
- Apps using a hard-coded Google issuer must allow a separate local provider configuration. For an app running on the host alongside `just joint`, use `http://127.0.0.1:4590` by default. For a browser on the host and an app in Docker, use a name that resolves to the published listener on the host and to the floci-gws network alias in Docker. One option is `workspace.test` with a host entry for `127.0.0.1`, a Docker network alias on floci-gws, and port 4590 on both sides. Use that exact issuer string in the application's discovery configuration.

### Parameters and claims

The authorization endpoint recognizes `client_id`, `redirect_uri`, `response_type=code`, `scope`, `state`, `nonce`, `code_challenge`, `code_challenge_method`, `login_hint`, and `hd`. Omitted `prompt` or `prompt=select_account`, omitted `access_type` or `access_type=online`, and omitted `include_granted_scopes` or `include_granted_scopes=false` are supported. `hd` may be the configured domain or `*`. The caller may send state and nonce and should verify their echoed values. When a PKCE challenge is supplied, exchange requires its matching verifier. Both `S256` and `plain` are accepted, with S256 preferred.

An invalid client or unregistered redirect URI returns HTTP 400 on the issuer. Other authorization errors return an OAuth error at a verified callback. The token endpoint returns JSON OAuth errors, including `invalid_client` with HTTP 401 and `invalid_grant` with HTTP 400. An invalid UserInfo token returns HTTP 401 and a Bearer challenge.

| Scope | Claims |
| --- | --- |
| `openid` (required) | Directory ID as `sub` and modeled Workspace domain as `hd`. |
| `email` | Primary `email` and `email_verified=true` for the modeled account. |
| `profile` | `name`, `given_name`, and `family_name`. |

The Google `userinfo.email` and `userinfo.profile` scope URL aliases are accepted. The ID token also includes `iss`, `aud`, `iat`, `exp`, `at_hash`, and the supplied `nonce`. Groups can be looked up through Directory `groups.list` with `userKey=<sub>`. The OIDC access token is usable at UserInfo only. Local/open Workspace API calls continue using their existing local credential behavior. GCP SDK calls use the application's separate backend credential against floci-gcp. Workspace delegated authorization uses a separate JWT bearer grant on the same token endpoint when enforcing mode is enabled. [DWD support](DWD_SUPPORT.md)

Authorization codes expire after 60 seconds and can be redeemed once. ID tokens and UserInfo access tokens expire after one hour. UserInfo rechecks current account eligibility and the primary email, and returns the current profile name. Suspending, archiving, or deleting the account, changing its primary email, or a committed `POST /_floci/state` import invalidates outstanding codes and access tokens. Changing only the profile name does not. The ID token captures the profile at code exchange. An import that remains applied with memory rollback disabled also retires earlier credentials, even when the request fails. Authorization codes are also spent by a failed redemption, such as a wrong `redirect_uri` or PKCE verifier; a client authentication failure leaves the code redeemable. In SQLite mode signing keys and fixture registrations are durable and excluded from JSON state export/import. Codes and UserInfo tokens are process-local. In memory mode, restarting also regenerates the signing key and discards fixture registrations. Relying-party sessions have their own lifetimes.

The emulator covers test-account sign-in. User password authentication, consent, incremental grants, refresh tokens, Google profile pictures, Google Workspace API scopes, and production identity verification are outside this contract.

The local issuer keeps up to 512 pending codes per client and 4,096 total. It also caps UserInfo access tokens at 4,096. A token exchange that hits capacity returns HTTP 503 `temporarily_unavailable` and leaves the code available until it expires. These are emulator resource limits.

## Verification

```sh
go test ./internal/server -run '^TestOIDC' -count=1
python3 scripts/e2e
# In a Python virtual environment:
python -m pip install playwright==1.65.2
python -m playwright install chromium
python scripts/oidc-browser-e2e
```

The browser check starts a disposable stack using the `just joint` Compose configuration. Docker assigns loopback ports for the issuer and relying party. Chromium maps their test hostnames to those ports, while the app uses the same issuer URL inside Docker. The test selects an account, follows the callback, verifies the session, and publishes and reads back a Pub/Sub message. It also checks that publishing requires a session.

To use a disposable local-mode stack you started with `just joint`, run the script with `--existing` and the same port environment variables. The test registers an OIDC fixture client in that stack, and attempts to clean up its Directory user and Pub/Sub resources after the run. The separate SDK gate verifies sign-in and Directory group lookup alongside the floci-gcp test bearer flow.
