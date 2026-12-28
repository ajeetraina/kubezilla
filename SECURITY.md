# Security Policy

KubeZilla acts on production clusters, so security is the whole point of the
project. See [docs/safe-autonomy.md](docs/safe-autonomy.md) for the architecture.

## Reporting a vulnerability

Please **do not** open a public issue, discussion or pull request for a
security vulnerability.

Report it privately through GitHub Security Advisories:
**[Report a vulnerability](https://github.com/ajeetraina/kubezilla/security/advisories/new)**
(the "Report a vulnerability" button on the repository's Security tab).

Please include:

- a description of the issue and its impact,
- steps to reproduce or a proof of concept,
- the affected version (`kz version`) and environment.

What to expect:

- acknowledgement within **3 business days**,
- an initial assessment within **7 days**,
- a fix or mitigation as fast as severity warrants, coordinated with you
  through the private advisory,
- credit in the advisory and release notes, if you wish.

We publish a GitHub Security Advisory (and request a CVE where appropriate)
once a fix is released.

## Supported versions

During the `v0.x` pre-1.0 phase, only the **latest minor release** receives
security fixes. Upgrade to the latest release before reporting if you can.

| Version          | Supported |
|------------------|-----------|
| latest `v0.x`    | yes       |
| older `v0.x`     | no        |

## Verifying releases

Every release ships SPDX SBOMs, a keyless cosign signature over
`checksums.txt` and GitHub build provenance attestations. See
[docs/verify.md](docs/verify.md).

## Our security posture (TL;DR)

- KubeZilla's own identity is **read-mostly**; it cannot mutate workloads directly.
- Every fix runs with an **ephemeral, least-privilege ServiceAccount** minted
  for that one plan, never with your own credentials.
- The model emits **typed plans**, never shell.
- Every mutating action ships a **rollback**; failed verification auto-reverts.
- Secret values are **redacted** before anything is sent to a model.
- `kube-system` and `kubezilla-system` are protected namespaces by default.

See also [AI_POLICY.md](AI_POLICY.md).
