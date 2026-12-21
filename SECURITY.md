# Security policy

## Reporting a vulnerability

Please do not open a public issue for security problems. Report them privately
through GitHub's "Report a vulnerability" feature on the repository's Security tab
(private vulnerability reporting). Include the affected version, steps to
reproduce, and the impact you observed.

We aim to acknowledge reports within a few working days and to publish a fix and a
release note once a fix is available.

## Supported versions

Only the latest release receives security fixes.

## Scope notes

* The service validates bearer JWTs from the configured OIDC issuer and keeps no
  sessions or secrets of its own apart from the MongoDB connection string.
* Never include tokens, connection strings or other credentials in reports or logs.
