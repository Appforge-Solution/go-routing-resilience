# Security policy

Security fixes target the latest release. Before the first release, use the default branch.

## Report privately

[Open a private security advisory](https://github.com/Appforge-Solution/go-routing-resilience/security/advisories/new)
with the affected version, a minimal reproducer using synthetic coordinates, the impact
and any suggested remediation. If private reporting is unavailable, contact
[AppForge Solution Kft.](https://appforge.hu) to arrange a private channel.
Keep sensitive details out of public issues. Remove credentials, real trip histories,
internal hostnames and personal data from reports.

## Deployment boundaries

- Configure trusted engine URLs at startup. Use TLS outside trusted networks and inject
  authentication through a private, concurrency-safe HTTP transport. Clients reject
  URL credentials and never follow redirects.
- Protect OSRM access logs and traces. Coordinates travel in the request path.
  Keep route geometry, request data, credentials and transport internals out of logs.
- Bound request sizes, matrix dimensions and concurrent requests at ingress. The
  response cap applies per call. Distinct in-flight keys can run concurrently.
- Use separate chains for different tenants or permissions. Coalesced work inherits
  the first caller's context values, and the cache key excludes context values.
- Only send sampled traffic to authorized shadow destinations. Treat comparison
  callbacks as handling sensitive location data.
- Require a successful call and explicit road provenance for billing. An estimate
  cannot establish road access, trip feasibility or price.
