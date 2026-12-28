# AI Policy

KubeZilla is an AI SRE, and many of its contributors use AI tools. This policy
covers both sides: how we accept AI-assisted contributions, and the hard limits
on what KubeZilla's own AI is allowed to do in your cluster.

## Part 1: AI-assisted contributions

AI-assisted contributions (code, tests, docs, reviews) are welcome on the same
terms as any other contribution.

1. **A human is accountable.** The person who opens the pull request owns
   every line in it: they must understand it, be able to explain it in review,
   and fix it if it breaks. "The model wrote it" is not an answer in review.
2. **It is reviewed like any other change.** AI-assisted pull requests get the
   same maintainer review, CI and lint gates as everything else. Maintainers
   may ask for a change to be split, simplified or rewritten.
3. **Tests are required.** New behaviour comes with tests that exercise it.
   Remediation code must still declare scoped RBAC and a verify/rollback pair
   (see [CONTRIBUTING.md](CONTRIBUTING.md)).
4. **No secrets to models.** Never paste credentials, kubeconfigs, tokens,
   private keys, customer data or unredacted cluster dumps into an AI tool
   while working on KubeZilla. Redact first.
5. **Licensing and DCO still apply.** You sign off each commit under the
   [DCO](CONTRIBUTING.md#dco), certifying you have the right to submit it
   under Apache 2.0. Do not submit generated output you could not license.
6. **Be upfront.** Mention significant AI assistance in the pull request
   description so reviewers know where to look harder. Low-effort, unreviewed
   bulk submissions will be closed.

## Part 2: What KubeZilla's AI is never allowed to do

These are design invariants, not settings. A change that weakens any of them
needs explicit maintainer approval under [GOVERNANCE.md](GOVERNANCE.md) and is
treated as a security issue. See [docs/safe-autonomy.md](docs/safe-autonomy.md)
for the architecture.

KubeZilla's AI never:

1. **Acts without a typed plan.** The model proposes a typed remediation plan
   (the exact patch, its rollback and the permissions it needs). It never
   emits or runs shell, and nothing changes in the cluster until a plan is
   compiled and approved.
2. **Uses your own credentials for fixes.** Each plan runs with a throwaway,
   short-lived ServiceAccount that KubeZilla mints for that plan, bound to a
   Role holding only the permissions the plan declared. Your kubeconfig
   identity is never used to apply a fix, and the scoped identity is revoked
   when the plan finishes.
3. **Skips verify or rollback.** Every mutating action ships with a verify
   step and a rollback. If verification fails, the change is reverted
   automatically.
4. **Sends secret values to a model.** Environment variable values and Secret
   data are redacted before any context (specs, events, logs) is sent to a
   model, local or hosted.

Found a way to make KubeZilla break one of these rules? That is a
vulnerability: please report it privately as described in
[SECURITY.md](SECURITY.md).
