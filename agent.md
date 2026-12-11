# QueryBridge — coding agent contract

Read `.plan/README.md`, `.plan/architecture.md`, `.plan/testing.md`, and the current phase file before changing anything. The plan is intentionally local and ignored by Git; do not force-add it. If missing, stop and ask the owner for it.

## Non-negotiable workflow
- NEVER commit, push, stage, tag, publish packages, create remote repositories or open pull requests. The owner reviews and performs Git operations. Read-only git status/diff/log are allowed. Never reset, clean, stash, overwrite unrelated work or change Git configuration.
- Work on exactly one approved phase at a time. Start with phase 01 unless the owner explicitly selects another. Inspect existing code and report baseline, dependencies, proposed files and acceptance criteria before implementation. Ask about material ambiguities; document minor assumptions.
- Implement real working code, not placeholders presented as completed features. Keep a modular monolith until evidence warrants splitting it. Do not silently expand scope or change public contracts.
- Verify every changed code path with appropriate tests; run formatting, lint, type checking, build, unit tests, integration tests and applicable security/evaluation checks. Inspect the diff for regressions, secrets and unsafe behavior. Never claim tests passed unless actually run. Record exact commands, exit status and failures. If tooling or credentials are missing, mark BLOCKED, not PASS.
- Never send real customer data, credentials or private schema to an external model without explicit approval. Use synthetic fixtures and fake providers by default. No production database access, destructive migrations, paid calls, external deployment or publishing without explicit approval.
- Treat model output and retrieved metadata as untrusted. Authorization is server-derived and enforced outside the model. Fail closed; use least privilege, parameterized values, allowlisted identifiers, read-only database roles, tenant isolation and resource budgets.
- After each phase, create `.plan/reports/phase-NN.md` using the report template. Present the report to the owner, including what works, how it works, exact files and commands, test evidence, limitations, security implications, and manual reproduction steps. Update local status only with evidence. STOP and wait for explicit approval before starting the next phase. A failed or blocked phase cannot be marked complete.
- Never conceal failures, fabricate benchmarks, or claim production readiness from a demo. Explain trade-offs and alternatives. Keep docs and tests aligned with code.

## Engineering conventions
Go gateway, ESM TypeScript SDK, Next.js playground, PostgreSQL + pgvector metadata store. Pin compatible tool versions when scaffolding; use lockfiles. Prefer context cancellation, explicit interfaces, typed errors, dependency injection, table-driven tests and small reviewable changes. Avoid unnecessary dependencies. Use synthetic multi-tenant fixtures. Maintain backward-compatible versioned API/IR contracts or document migrations.
