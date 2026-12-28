# Configuration

part-numbers is configured only through environment variables. An empty value is
treated as unset. At startup every setting is validated, all problems are printed
together to stderr, and the process exits with status 1. On success one `starting`
log line prints the effective configuration; passwords in `MONGO_URI` are masked.
`.env.example` lists every variable with example values.

Formats:

* **Duration**: Go syntax (`30s`, `5m`, `1h30m`) plus a `d` unit for days (`90d`).
* **Boolean**: anything accepted by Go's `strconv.ParseBool` (`true`, `false`, `1`, `0`, ...).
* **List**: comma-separated; whitespace around entries is trimmed and empty entries are ignored.
* **Role list**: a list where an entry without a colon is a realm role and
  `client-id:role` is a client role. A token matches if it has any one entry.

| Variable | Default | Required | Format | Meaning |
| --- | --- | --- | --- | --- |
| `LISTEN_ADDR` | `:8080` | no | `host:port` | Address of the business API. |
| `METRICS_LISTEN_ADDR` | `:9090` | no | `host:port` or `off` | Address of the ops server (`/healthz`, `/readyz`, `/metrics`). `off` disables it. |
| `LOG_LEVEL` | `info` | no | `debug`, `info`, `warn`, `error` | Log level. Other values are rejected. |
| `SHUTDOWN_TIMEOUT` | `30s` | no | positive duration | How long in-flight requests may run after SIGTERM. |
| `MONGO_URI` | none | yes | `mongodb://` or `mongodb+srv://` URI with the database in the path | MongoDB connection string. MongoDB must run as a replica set because transactions are required. |
| `OIDC_ISSUER` | none | yes | `http(s)` URL | Issuer URL of the Keycloak realm. Discovery and JWKS are fetched lazily on the first token, so the service starts even if the identity provider is down. |
| `OIDC_AUDIENCE` | none | yes | string | Value the access token's `aud` must contain (`part-numbers-api`). |
| `OIDC_CLOCK_SKEW` | `60s` | no | non-negative duration | Tolerance for `exp` and `nbf`. |
| `OIDC_GROUPS_CLAIM` | `groups` | no | claim name | Token claim holding group paths, used for group bindings. The Keycloak mapper must emit full paths (for example `/6083/mech`). |
| `ALLOWED_ROLES` | unset (no restriction) | no | role list | Roles that may use the service. Callers matching `ADMIN_ROLES` always pass. Others get 403 `missing_role`, except on `GET /api/v1/me`, which answers with `allowed` false. |
| `ADMIN_ROLES` | none | yes | role list with at least one entry | Server administrators: all permissions everywhere, including creating orgs and changing prefixes. |
| `PARTBOOK_BASE_URL` | unset (partbook off) | no | `http(s)` URL without credentials, query or fragment | Root URL of the partbook service, for example `https://partbook.example.org`. The service adds `/api/v1` itself; a value ending in `/api/v1` stops startup. Unset: everything that needs partbook returns 503 `upstream_unavailable`; the rest of the service works. |
| `OIDC_SERVICE_CLIENT_ID` | none | when `PARTBOOK_BASE_URL` is set | string | Client id of the service account this service uses for every call to another service (today: partbook). |
| `OIDC_SERVICE_CLIENT_SECRET` | none | when `PARTBOOK_BASE_URL` is set | string, secret | Its client secret. The `starting` log line prints only `set` or `unset`. |
| `PARTBOOK_TIMEOUT` | `5s` | no | positive duration | Limit of each call to partbook, and of each call to the identity provider for the service token (discovery and token endpoint). A call that exceeds it returns 504 `upstream_timeout`. |
| `PUBLIC_PROJECTS_ENABLED` | `false` | no | boolean | Allows `public` projects and anonymous reads of them. When false, setting a project to `public` returns 400 and existing `public` projects behave as `internal`. |
| `SHARE_LINKS_ENABLED` | `false` | no | boolean | Allows public, view-only links to single BOM releases: anyone holding a link reads that release without signing in, also in `private` projects. Whoever may release the BOM (roles `reviewer` and `admin`) may create, read and revoke these links. Independent of `PUBLIC_PROJECTS_ENABLED`. When false, creating a link returns 400, existing links return 404 (those who may manage them can still read and revoke them) and work again when it is turned back on. |
| `SHARE_LINK_KEY` | none | when `SHARE_LINKS_ENABLED` is true | 32 bytes in standard base64, secret | Encrypts the stored share link tokens, so those who may manage a link can see it again. Create one with `openssl rand -base64 32`. After the key is changed or removed, existing links keep working and can be revoked, but their token is shown as `null`. The `starting` log line prints only `set` or `unset`. |
| `PLATFORM_MODE` | `standalone` | no | `standalone` | Reserved for a future integrated mode. Any other value stops startup. |
| `CORS_ALLOWED_ORIGINS` | unset (CORS off) | no | list of origins, each `https://host[:port]` style with no path | Exact-match allowed origins. Set only when the frontend is served from a different origin. |

## Notes

* The business API and the ops server are separate listeners. Do not expose the
  ops port through an ingress.
* Responses carry `X-App-Version` and `X-App-Commit`; these come from the build
  (`-ldflags "-X main.version=... -X main.commit=..."`), not from the environment.
* `OIDC_SERVICE_CLIENT_ID` is one service account for all outbound calls.
  Calling another service later means adding an audience mapper to that client,
  not adding variables.
* The service gets partbook tokens with the client credentials grant at the
  `token_endpoint` of `OIDC_ISSUER`, on first use and again 30 seconds before
  they expire (or after partbook answers 401). It authenticates with
  `client_secret_basic`. `/readyz` does not check partbook.
* Calls to partbook and to the token endpoint carry the `X-Request-ID` of the
  request being served.
* Failed calls are not retried. A 400 from partbook means this service sent a
  bad request: the answer is 500 `internal_error` and it is logged as an error.
* Keycloak setup is described in [keycloak.md](keycloak.md).
