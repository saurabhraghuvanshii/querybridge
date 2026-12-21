# ADR 0026 — Public adapter packages and guarded compatibility

Status: proposed (phase 18). Extends [ADR 0017](0017-adapter-platform.md). Guides: [authoring](../adapters/authoring.md), [compatibility](../compatibility.md).

## Context
The adapter contract is meant for other people's code, but it was under `internal/`, where Go forbids other modules to import it. Making it public also makes it a promise. Several other formats (API, plan, policy, snapshots) were versioned, but no test noticed when one of them lost something.

## Decision
**Two small public packages.** `pkg/adapter` has the contract and the query and schema types that `Compile` needs. `pkg/adapter/conformance` has `Run`, `Load`, `Fixture` and `Now`. They contain type aliases and thin functions, no logic. An external adapter is therefore the same Go type to the registry as a built-in one, and nothing has to be converted.

**Only what an adapter needs.** Not exported: the registry, schema discovery (it needs the gateway's credentials), negotiation, and the query corpus as a list. Adding later is easy, removing is not.

**Extra adapters are passed in, at build time.** `builtin.New` takes them after the built-in ones. The same checks apply, and a built-in kind cannot be replaced. The host-facing package (phase 11) should offer one option that passes them on:
```go
func WithAdapters(adapters ...adapter.Adapter) Option
```
Plugins at run time stay out, as in ADR 0017.

**The example is a real module.** `examples/external-adapter` has its own `go.mod`. If something needed is not public, it does not compile, and `check.sh` fails.

**Baselines in tests.** The Go surface is compared exactly, including everything reachable through the aliases. For the API and the SDK, only removals and new demands fail, so that other work can add to them freely. Migration checksums and the hashes of one stored policy and one snapshot are pinned.

## Evidence
The example passes the conformance suite and supports 41 of the 78 shared queries. 17 queries with hand-worked results run against a stand-in service over HTTP. That service was written by the author of the adapter, so it does not prove an independent reading of the IR. Results of the mutation tests are in the phase report.

## Consequences
- A change in `internal/ir`, `internal/schema` or `internal/adapter` can now be a breaking change. The test says so.
- Other modules get `pgx` as an indirect dependency, because `internal/schema` contains the PostgreSQL store. Moving the store to its own package would remove it.
- Go's documentation shows aliases of internal types without their fields. The surface file and `go doc` on the internal package help until the types move.
- Until phase 11 is merged, an external module can test an adapter but not start a gateway with it.

## Alternatives considered
| Option | Why not |
|---|---|
| Move `internal/ir`, `internal/schema` and `internal/adapter` to `pkg/` | Publishes validators, stores and helpers nobody should depend on, and touches nearly every file |
| Separate public types, converted at the boundary | Two copies of the IR that can drift, and unexported validation results would be lost |
| An adapter as a separate process behind HTTP or gRPC | Better isolation, but a protocol to version and a failure mode in each query. Reconsider for adapters by third parties one does not trust |
| Checking Go compatibility with `apidiff` | Compares with a published version; there is none |
| Exact comparison for the API too | Each addition would need a baseline update in work that does not break anyone |
