# Release checklist

Releasing is the owner's decision and the owner's action. No script here tags, pushes or publishes. **Nothing has been released so far.**

## Decide first
| Question | State | Why it blocks |
|---|---|---|
| Licence | decided: MIT, for everything in this repository (2026-12-22) | |
| Business goal, what stays open | **open** ([positioning](product/positioning.md)) | decides the names of packages and what is announced |
| How long old versions are supported | proposal: six months ([compatibility](compatibility.md)) | a promise to users |
| Where to report security problems | **open** | needs an address, then a `SECURITY.md` |
| Evaluation with a real model | small run done, 40 questions, no advantage over text-to-SQL ([result](evaluation.md#first-run-with-a-model)); full run open, 32–89 USD | the release notes must not claim accuracy |

The first version should be 0.x: the API is a draft and may still break.

## Check
From a clean checkout of the commit to be released:

| Step | Command | Covers |
|---|---|---|
| 1 | `scripts/check.sh` | formatting, analysis, unit tests, offline evaluation, builds, licences, known vulnerabilities |
| 2 | `scripts/integration.sh` | real databases, containers, SDK, MCP, telemetry |
| 3 | `scripts/playground-e2e.sh` | browser tests |
| 4 | `scripts/eval.sh --write` | labels and wrong answers on a database; the results then name this commit |
| 5 | `scripts/rehearsal.sh --clean` | step 1 again with empty caches, image from nothing, install, backup, restore, upgrade, rollback |
| 6 | read | [threat model](security/threat-model.md), [limitations](engineering-report.md#limitations), [API changelog](api/CHANGELOG.md): still true? |

Set `QB_REHEARSAL_OLD` to the last release once there is one. If the performance may have changed, run `scripts/bench.sh` too (50 minutes).

## Version
1. API: remove `-draft` in `api/openapi.yaml` only when you want to keep the promises in [compatibility.md](compatibility.md).
2. SDK: `version` and `private` in `sdk/typescript/package.json`. The module name `@querybridge` must belong to you.
3. Changelog entry with everything marked **changed**.
4. Commit, tag `vX.Y.Z`, build the image with `VERSION` and `COMMIT` ([how](operations/self-hosting.md#install)). Check `docker run --rm <image> -version`.

## Publish
1. Image: push, note the digest, and tell users to pin it.
2. Go packages in `pkg/`: the tag is the release. It cannot be taken back once a proxy has it.
3. SDK: `npm publish --dry-run` first and look at the file list.
4. Notes: what works, what is not tested, how to upgrade.

## Take back
- A bad image: point users to the last good digest. Never move a tag.
- A bad Go version: `retract` in `go.mod` with the next one. A bad SDK version: `npm deprecate`.
- With a migration, users go back by [restoring a backup](operations/runbook.md#rollback). Say so in the notes.
