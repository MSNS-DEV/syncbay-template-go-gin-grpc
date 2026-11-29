# Security Policy

## Supported versions

| Version | Supported          |
| ------- | ------------------ |
| 1.x     | Yes                |
| < 1.0   | No                 |

Fixes land on `main` and ship in the next 1.x release. Older releases do not get backports; upgrade to the latest 1.x.

## Reporting a vulnerability

**Do not open a public issue, discussion or pull request for a security problem.**

Use GitHub's private vulnerability reporting:

1. Open the **Security** tab of [this repository](https://github.com/MSNS-DEV/syncbay-template-go-gin-grpc/security).
2. Click **Report a vulnerability** (direct link: https://github.com/MSNS-DEV/syncbay-template-go-gin-grpc/security/advisories/new).
3. Describe the problem, the affected version or commit, and how to reproduce it.
   A minimal proof of concept helps. Leave real secrets and personal data out.

Only the maintainers can read the report. We discuss the fix with you in the
private advisory, credit you in the advisory and the release notes if you want,
and publish the advisory once a fixed release is out.

MSNS-DEV is a small team. We aim to acknowledge a report within 7 days and to
keep you updated until it is resolved.

## Scope

In scope: the code, `Dockerfile`, `compose.yaml`, `syncbay.json` and CI
workflows in this repository, for example authentication or authorisation
bypasses, injection, cross-site scripting, request forgery, secrets in logs
or images, rate-limit bypasses and resource exhaustion.

Out of scope: weak passwords or tokens you chose yourself, findings that need a
compromised host or a malicious operator, the demo credentials of the local
`compose.yaml` stack, and problems in third-party services (report those to
their maintainers). A vulnerability in the Syncbay platform itself can be sent
through the same private form; we route it to the platform team.
