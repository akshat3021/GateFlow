# Security

GateFlow is an educational gateway. No release is claimed to be hardened
for untrusted internet traffic.

## Safe operation

- Keep demo listeners, the dashboard, raw metrics and Redis on loopback.
- Admin Host validation reduces DNS-rebinding exposure but is not
  authentication. Never forward the admin prefix from a public proxy.
- Do not use mock upstreams for real services or real credentials in demos.
- GateFlow accepts plain HTTP. Real credentials require a separately
  configured trusted TLS boundary; trusted-proxy identity is not implemented.
- Keep API keys in the environment, not JSON, shell history or Git. Use
  distinct synthetic keys for demos and rotate credentials if disclosed.
- Redis support is local/trusted; no Redis authentication, TLS or HA claim.
  An unavailable rate-limit backend fails closed on protected traffic.
- Configured upstreams are operator-controlled trusted destinations.

## Reporting

If private vulnerability reporting is enabled, use the repository's
Security tab. Otherwise contact the repository owner privately before
posting exploit details. Include the affected commit, minimal reproduction
with synthetic data, and expected versus actual behavior. Do not include
real API keys, private URLs or customer data. There is no guaranteed
response time or supported-version SLA.
