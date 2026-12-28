# Keycloak setup

part-numbers validates bearer access tokens issued by a Keycloak realm. This page
lists what to create in the realm, in the order: clients, mappers, roles, token
lifetimes, logout redirect. Replace every placeholder (`<...>`) with your values.

## Clients

| Client | Type | Purpose |
| --- | --- | --- |
| `part-numbers-web` | public, Authorization Code with PKCE (S256) | The browser frontend, which lives in a separate repository. Register it now. |
| `part-numbers-api` | audience only | The value of `OIDC_AUDIENCE`. It is added to tokens by a mapper; no login flow is needed. Create it as a client only if you want to hang API-specific client roles on it or serve service accounts. |

For `part-numbers-web`:

* Standard flow on, direct access grants off, implicit flow off.
* Valid redirect URIs: `https://<frontend-host>/auth/callback`.
* Valid post logout redirect URIs and web origins: `https://<frontend-host>`.
* Full scope allowed **off**. Assign only the roles needed through the dedicated scope.

## Mappers

Add these to the dedicated scope of `part-numbers-web`.

1. **Audience mapper**: included client audience `part-numbers-api`, add to access token on.
   The API rejects tokens whose `aud` does not contain `OIDC_AUDIENCE` (401).
2. **Group Membership mapper**: token claim name `groups` (or the value of
   `OIDC_GROUPS_CLAIM`), **Full group path on**, add to access token on. Group
   bindings compare full paths (for example `/6083/mech`); a binding on `/6083`
   also covers `/6083/mech` but not `/60831`. If the claim holds names without a
   leading `/`, the service only does exact matches and logs a warning.

3. **User Attribute mappers** for `name_preference` and `name_order_preference`:
   user attribute and token claim name as given, claim JSON type String, add to
   access token on. Without them people's name display preferences are unknown to
   clients of this API.

The other name claims (`name`, `given_name`, `family_name`, `middle_name`,
`nickname`) come from the default `profile` client scope. All of them must be in
the access token: the service does not call the userinfo endpoint. It stores them
and returns them as the `profile` of a user; a claim that is missing, not a string
or longer than 200 characters is left out.

Roles are read from the access token: realm roles from `realm_access.roles` and
client roles from `resource_access.<client>.roles`. The default `roles` client
scope provides both.

## Roles

The service does not require specific role names; reuse existing roles and point the
configuration at them:

* `ADMIN_ROLES` (required): roles that make a user a server administrator.
* `ALLOWED_ROLES` (optional): roles that may use the service at all. Unset means
  every signed-in user may.

Use `name` for a realm role and `<client-id>:<role>` for a client role, for example
`ADMIN_ROLES=part-numbers-admin,part-numbers-api:admin`. Project and org access is
managed inside the service with bindings (groups, realm roles, client roles, users),
not in Keycloak.

A binding gives its subject one or more of the built-in roles `viewer`, `editor`,
`reviewer` and `admin` (`GET /api/v1/roles` lists what each grants). The roles are
not ranked: a user holds everything granted by every binding that matches them.
Releasing a BOM takes `reviewer` or `admin`. Where share links are enabled
(`SHARE_LINKS_ENABLED`), the same roles can make a release public with a link, also in a
`private` project, so give `reviewer` only to people who may decide that.

## Service account for outbound calls

Needed only when `PARTBOOK_BASE_URL` is set. part-numbers reads partbook as
itself and never forwards a user's token.

`part-numbers-svc` is the single service account for every outbound call. To call
another service later, add an audience mapper for it to this client; there are no
further variables to set.

1. Create the client `part-numbers-svc`: confidential (client authentication on),
   **Service accounts** on, standard flow off, direct access grants off, implicit
   flow off.
2. In its dedicated scope add an **Audience mapper**: Included Client Audience
   `partbook-api`, add to access token on.
3. Full scope allowed **off**; give the dedicated scope only the role of step 4.
4. If partbook sets `ALLOWED_ROLES`, assign one of those roles to the service
   account of `part-numbers-svc`. It only reads: never give it a role listed in
   partbook's `MAINTAINER_ROLES`.
5. Put the client id and secret in `OIDC_SERVICE_CLIENT_ID` and
   `OIDC_SERVICE_CLIENT_SECRET`. Keep the secret in a secret store, not in the
   repository.

In a cluster with a NetworkPolicy, allow egress from part-numbers to partbook and
to the Keycloak token endpoint.

## Token lifetimes and sessions

* Access token lifespan: 5 minutes.
* Revoke Refresh Token on, Refresh Token Max Reuse 0 (refresh token rotation).
* Do not request `offline_access`.
* SSO Session Idle: choose for your usage, for example 30 minutes to a few hours.

## Logout redirect

The frontend ends the session with `signoutRedirect` and a
`post_logout_redirect_uri`. Register that URL under valid post logout redirect URIs
of `part-numbers-web`.

## Service configuration

```
OIDC_ISSUER=https://<keycloak-host>/realms/<realm>
OIDC_AUDIENCE=part-numbers-api
OIDC_GROUPS_CLAIM=groups
ADMIN_ROLES=<role>
```

See [configuration.md](configuration.md) for the full list.
