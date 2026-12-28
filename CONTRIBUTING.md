# Contributing to KubeZilla 🦖

First off — **thank you**. KubeZilla is built in the open, by the community, for the community. Whether it's a typo fix, a new analyzer, or a whole remediation strategy, you're welcome here.

## Ways to contribute

- 🐛 **Report bugs** — open an issue with the bug template.
- 💡 **Propose ideas** — analyzers, remediation strategies, integrations.
- 📝 **Improve docs** — docs PRs are first-class and always appreciated.
- 🧑‍💻 **Write code** — look for [`good first issue`](https://github.com/ajeetraina/kubezilla/labels/good%20first%20issue) and [`help wanted`](https://github.com/ajeetraina/kubezilla/labels/help%20wanted).

New contributors get a mentor on their first non-trivial PR. Just ask in the issue.

## Development setup

```bash
git clone https://github.com/ajeetraina/kubezilla
cd kubezilla
make build      # builds bin/kz
make test       # runs unit tests
make run        # runs analyze against your current kubecontext
```

You'll want:
- Go 1.26+
- A cluster (`kind` is perfect — `kz demo` will create a broken workload for you)
- An LLM key (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, ...) or a local Ollama for offline dev

## Adding an analyzer

Analyzers are the easiest, highest-impact contribution. Implement the `analyzer.Analyzer` interface in `internal/analyzer/`, register it, and add a table-driven test. See `internal/analyzer/pod.go` for the canonical example.

## Adding a remediation strategy

Remediation strategies turn a diagnosis into a typed `RemediationPlan`. They live in `internal/remediation/`. **Every strategy must declare its required RBAC verbs and a verify/rollback pair** — this is what keeps KubeZilla safe. PRs without rollback will be asked to add one.

## Pull request checklist

- [ ] `make fmt vet test` passes
- [ ] New behavior has tests
- [ ] Remediation code declares scoped RBAC + verify + rollback
- [ ] Docs updated if user-facing
- [ ] Commits are signed off (`git commit -s`) per the DCO
- [ ] AI-assisted changes follow [AI_POLICY.md](AI_POLICY.md)

## DCO

Every commit must be signed off under the [Developer Certificate of Origin](https://developercertificate.org/) (DCO). By signing off you certify that you wrote the change, or otherwise have the right to submit it under the project's Apache 2.0 license.

Add the sign-off with `-s`:

```bash
git commit -s -m "analyzer: detect CrashLoopBackOff on init containers"
```

This appends a trailer matching your git `user.name` and `user.email`:

```
Signed-off-by: Jane Doe <jane@example.com>
```

Forgot it? Fix the last commit with `git commit --amend -s --no-edit`, or a whole branch with `git rebase --signoff main`, then force-push your branch.

## AI-assisted contributions

AI-assisted contributions are welcome under the rules in [AI_POLICY.md](AI_POLICY.md): you stay accountable for every line, the change is reviewed like any other, it comes with tests, and no secrets go to a model.

## Code of Conduct

By participating you agree to the [Code of Conduct](CODE_OF_CONDUCT.md) (the CNCF Code of Conduct). Project roles and decision making are described in [GOVERNANCE.md](GOVERNANCE.md). Be kind. 🦖
