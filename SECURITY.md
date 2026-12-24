# Security policy

## Reporting a vulnerability

Report vulnerabilities privately through
[GitHub security advisories](https://github.com/Ken501/proxmox-operator/security/advisories/new),
not in a public issue. Include the version, what an attacker could do, and how to
reproduce it.

This is a small project maintained in spare time, so there is no guaranteed response time.
Reports are handled as time allows. We agree on when to publish with you, and credit you if
you like.

## Supported versions

While the project is on `v0.x`, only the latest release gets security fixes.

## Security design

[docs/security.md](docs/security.md) explains the permissions the operator needs in
Kubernetes and Proxmox, how it protects credentials, and the limits of that protection.
