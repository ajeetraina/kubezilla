# Governance

KubeZilla is an open source project under the Apache 2.0 license. This
document describes how the project is run today and how it intends to grow.

## Roles

- **Users** run KubeZilla and report bugs and ideas.
- **Contributors** send issues, docs, code and reviews. Anyone can be a
  contributor; see [CONTRIBUTING.md](CONTRIBUTING.md).
- **Maintainers** (listed in [MAINTAINERS.md](MAINTAINERS.md)) review and merge
  changes, triage issues, cut releases, handle security reports and steward
  the roadmap.

## Decision making

KubeZilla is **maintainer-led** and works by **lazy consensus**:

1. Proposals happen in the open, as a GitHub issue or pull request.
2. If no maintainer objects within a reasonable time (at least 72 hours for
   significant changes; normal review for routine ones), the proposal is
   accepted.
3. An objection must come with a reason and, ideally, an alternative. The
   discussion continues until it is resolved.
4. If consensus cannot be reached, maintainers decide by simple majority. While
   there is a single maintainer, the project lead decides.

Changes to the safety model (typed plans, scoped credentials, verify and
rollback, redaction; see [docs/safe-autonomy.md](docs/safe-autonomy.md) and
[AI_POLICY.md](AI_POLICY.md)) and to this document need explicit approval from
a maintainer, never lazy consensus alone.

## Becoming a maintainer

Contributors who have shown sustained, high-quality contributions (code,
reviews, docs, triage or community work) and good judgement about the safety
model can be nominated by any maintainer. A nomination is accepted by lazy
consensus of the existing maintainers and recorded by a pull request to
[MAINTAINERS.md](MAINTAINERS.md).

Maintainers who become inactive for six months or more may move to emeritus
status, by their own choice or by maintainer consensus.

## Releases and security

Releases are cut by maintainers from tags on `main` and are signed and
attested in CI (see [docs/verify.md](docs/verify.md)). Vulnerabilities are
handled privately as described in [SECURITY.md](SECURITY.md).

## Code of Conduct

All participants follow the [Code of Conduct](CODE_OF_CONDUCT.md), which adopts
the CNCF Code of Conduct.

## Path to CNCF Sandbox

The project intends to apply to the [CNCF Sandbox](https://www.cncf.io/sandbox-projects/).
To prepare, it maintains:

- vendor-neutral, open governance (this document) and a public roadmap
  ([ROADMAP.md](ROADMAP.md)),
- the CNCF Code of Conduct and DCO sign-off on every commit,
- a private vulnerability reporting process and signed, attested releases,
- an OpenSSF Scorecard run on every push to `main`.

If KubeZilla is accepted, project assets (trademarks, domains, repository)
move to the CNCF, and this document will be updated to follow CNCF
governance requirements, including growing the maintainer group across more
than one organisation.
