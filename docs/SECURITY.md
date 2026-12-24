# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in FUSE, please report it responsibly.

**Do not open a public GitHub issue for security vulnerabilities.**

Report it privately on GitHub instead:

1. Open [Report a vulnerability](https://github.com/open-source-cloud/fuse/security/advisories/new)
2. Describe the vulnerability and the steps to reproduce it

Only you and the maintainers can see the report. If you cannot use GitHub, use the contact page at
[uranus.com.br](https://uranus.com.br/contact) and ask for a private channel, without the details.

We will acknowledge receipt within 48 hours and provide a timeline for a fix.

## Supported Versions

| Version | Supported |
| ------- | --------- |
| Latest release | Yes |

## Security Measures

- Container images are scanned with [Trivy](https://github.com/aquasecurity/trivy) on every release
- CodeQL scans the code, and Dependabot watches the dependencies
- Production images use `alpine:3.25` with only Tesseract, CA certificates and time zones added, and run as a non-root user
- Containers run as non-root user
- Static binary with CGO disabled
- Code quality enforced via golangci-lint v2
