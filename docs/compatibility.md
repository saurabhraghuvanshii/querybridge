# Versions and compatibility

What users of QueryBridge can rely on, what counts as breaking, and which test notices it.

**Today nothing is released.** The API is a draft, the SDK is version 0.0.0 and private, and the Go module has no tag. Breaking changes are still allowed, but they are deliberate and written down. The rules for "after 1.0" apply from the first release; the tests apply now.

## Overview
| Surface | Version | Where it is checked | Noticed by |
|---|---|---|---|
| HTTP API | path `/v1`, header `QB-API-Version`, `info.version` in the spec | other versions get 400 | `TestAPIKeepsWhatClientsUse`, contract tests |
| Query plan | `qb.ir/v1` in each document | other versions are rejected | `TestFormatVersions`, IR corpus |
| Schema snapshot | `qb.schema/v1` | on upload and on every read | `TestStoredDocumentsStayReadable` |
| Access policy | `qb.policy/v1` | on upload and on every read | `TestStoredDocumentsStayReadable`, `TestDocumentedExample` |
| Adapter contract | `qb.adapter/v1` in the manifest | the gateway does not start | `TestSurface`, external example |
| Go packages in `pkg/` | module version | compiler | `TestSurface` |
| TypeScript SDK | package version | compiler | `TestSDKKeepsItsExports`, SDK tests |
| Metadata database | numbered migrations with checksums | `/readyz` fails | `TestMigrationsAreNotEdited` |
| Model prompt | `intent/vN` in every answer | not checked | `TestPromptTemplateIsPinned` |
| Compiled query text | `dialect`, adapter `version` | host checks `dialect` | golden files |

Formats are versioned separately on purpose. A new policy format does not force a new query plan.

## General rules
- **Additive changes** keep the version. **Breaking changes** need a new one and a description of how to move.
- After 1.0, an old major version of the API and the SDK stays supported for at least six months after its successor. *This period is a proposal; the owner decides.*
- A change that closes a security hole may break a rule. It is announced as such.
- An error may turn into a success, for example when an operator gets supported. A success may not turn into a different success without notice.

## HTTP API
| Not breaking | Breaking |
|---|---|
| New endpoint, optional request field, response field, error code, warning, enum value | Removing or renaming any of these, or changing a type |
| A new scope for a new endpoint | A new required field, header or parameter |
| Better error messages | A new scope for an existing endpoint; another status or code for the same problem |

Clients must ignore unknown fields, and treat unknown codes, kinds and dialects as "not supported" instead of failing. Branch on `code`, never on `message`.

The test compares the spec with a baseline. It does not notice changed behaviour behind the same shape, a narrower pattern or limit, or a field that becomes nullable. Reviewers have to.

## Query plan (`qb.ir/v1`)
- Not breaking: new optional fields and new operators. Plans that were valid stay valid and mean the same.
- Breaking: removing or renaming anything, stricter limits, another meaning. **Null, time zone and decimal rules are part of the meaning.**
- A user interface that edits plans should show an operator it does not know as read-only, and send it back unchanged.
- The canonical form is guarded by golden files. Hosts may store plans, so `/validate` has to accept old ones. Plans are checked against today's schema and policy, so an old plan can still be refused.

## Schema snapshots and policies
Both are stored with a hash of their normalized form and refused if it no longer matches. This catches altered rows, but it also means that **a change to normalization would make every stored document unreadable**. The test pins the hash of one document per format. A field that is added has to be left out of the output when it is empty.

For policies, an unknown field is an error, never ignored: an ignored restriction would open access. So an older gateway refuses a policy that uses newer fields. Upgrade the gateway first, then the policy.

Changing which rows or columns an existing policy grants is breaking, in both directions.

## Adapter contract
| Not breaking | Breaking |
|---|---|
| A new optional interface next to `Adapter` | A new method in `Adapter` |
| A new capability field whose zero value means "no" | Another meaning for an existing field |
| A new field in `Request`, **if** the gateway refuses adapters that do not declare they handle it, as with `row_filters` | A new restriction that existing adapters would silently ignore |
| A new operator or column category | Removing one |
| New checks or queries in the conformance suite | Removing `Run` or `Load` |

New checks in the suite can make an adapter fail that used to pass. That shows a fault that was there before; it is listed in the release notes.

The registry compares `qb.adapter/v1` and `qb.ir/v1` exactly. An adapter for another version stops the gateway from starting instead of giving wrong queries.

`pkg/adapter` consists of aliases, so an edit in `internal/ir` or `internal/schema` can break adapters. `TestSurface` therefore lists every field and method that can be reached. It fails for additions too: something added by accident has to be supported later. After an intended change:
```bash
go test ./pkg/adapter -update      # then review the diff of testdata/surface.txt
go test ./internal/compat -update  # baselines of the API and the SDK
```
Before the first tag, the types' own packages may still move. After 1.0, Go's rule applies: a breaking change needs `/v2` in the module path.

## TypeScript SDK
- One major version of the SDK speaks one major version of the API. Newer SDKs work with older gateways as far as the endpoints exist.
- Breaking: removing or renaming an export or a method, a new required option, a narrower return type, dropping a Node version, and going back to CommonJS or needing a runtime dependency.
- The baseline has names only. A changed type is found by the compiler in the tests and by the example that runs against a real gateway.

## Metadata database
- Migrations only go forward. A file that has been released never changes, because databases compare its checksum. Mistakes get a new migration.
- A new gateway needs `querybridge migrate` first and says "not ready" until then. An older gateway refuses a database with newer migrations, so going back means restoring a backup.
- During an upgrade, old and new gateways cannot serve at the same time once a migration has run. Changing that would need a rule that each migration works with the previous release. *Open.*

## Prompt versions
The prompt is not a contract. Its version is in `generation.prompt_version` so that answers can be traced and evaluations compared. Any change to the text needs a new version, and a test holds its hash. The same version can still give other answers: the model and the schema matter too. Answers for the same question may change in any release.

## Compiled queries
The text for the same plan can change in a minor release, as long as it returns the same rows. Golden files show each change in review. Do not parse it, and compile again rather than storing it for long. A dialect whose readers would break gets a new name, such as `efl/2`.

## Checklist for a change
1. Which surfaces above does it touch?
2. Do the baselines fail? Then decide whether that is intended before you use `-update`.
3. Would an old client, adapter, policy or database get a **different result without an error**? Then it is breaking, whatever the shape looks like.
4. Write it in the [API changelog](api/CHANGELOG.md), and mark behaviour changes as **changed**.
