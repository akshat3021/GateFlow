# Changelog

## v0.1.0 — release candidate (publication pending)

- Configurable reverse proxy with path validation and request-size limits.
- Round-robin and least-connections pools with active health checks.
- Environment-based API keys, bounded token-bucket limits, circuit breakers.
- Optional atomic shared quotas using a local Redis instance.
- Local metrics and embedded monitoring dashboard; sanitized access logs.
- Reproducible benchmarks with measured Windows results and raw evidence.
- Windows and Linux AMD64 package builds, archive smoke test and checksums.
- MIT license, deployment guide and security policy.

The first release is an educational systems-engineering milestone. See
PERFORMANCE_REPORT.md and DEPLOYMENT.md for measured results and limitations.
