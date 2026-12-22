# ADR 0016 — Graph-based schema retrieval: connecting tables, safe join routes, ambiguity

Status: proposed (phase 08). Extends [ADR 0015](0015-schema-and-vocabulary-retrieval.md); the prompt becomes `intent/v3`.

## Context
Search finds tables whose words match the question. "Customers who bought sneakers" also needs `orders` and `order_items`, which nobody mentions. Three more things go wrong with joins:
- the shortest connection can be the wrong one (customers and products are closer through reviews than through orders);
- two tables can be linked twice (`employee_id` and `approved_by`), and the question may not say which link it means;
- joining two children of one parent repeats rows and inflates sums.

## Decision
**Graph (`internal/graph`).** Resources are nodes; every foreign key and declared relationship is an edge, usable in both directions. Each direction knows whether it is to-one, by the same rule the compiler applies.
- It is built per request from the caller's **effective schema only**. Hidden tables, columns and relationships are not in it, so no path can use or reveal them.
- Relationships on the tenant column alone are left out. Otherwise every table would be connected to every other through the tenant. Composite keys that contain the tenant column stay.
- Two links over the same columns are one edge.

**Paths.** A breadth-first search returns all simple paths within a hop limit (4 for retrieval, 6 at most), not just the shortest. It only follows edges that can still reach the target and stops at 64 paths or 20,000 edges.

**Ranking.** Lower cost is better: 1 per hop, up to 0.5 less when the question names the relationship's key and up to 0.5 less for a table on the way that search also found, plus 3 when the path would repeat rows. A path up to 1 hop costlier than the best is kept as an alternative.

**Safe joins.** A path is joinable when some table on it, the base, reaches both ends by to-one steps, at most three each way (the IR's limit). A query on the base sees each of its rows once, so aggregates are right. Paths without a base (refunds and order lines of one order) can only be used as an `exists` filter.

**Expansion.** When the schema is selected, the ranked list becomes: each of the five best search results, followed by the tables that connect it to the earlier ones; for the best three also the tables their keys point at; then the other search results; then tables two keys away. Only joinable connections are added. `QB_RETRIEVAL_MAX_RESOURCES` still limits the total.

**What the model gets.** For tables the question names, the request carries ready-made routes as IR steps, with the base to query, or an `exists` path. This also happens when the whole schema is sent. Alternatives are listed together and marked `ambiguous` when the question does not favour one.

**Ambiguity.** The model is told to ask when an ambiguous link changes the result. The gateway does not depend on that: if a valid query uses one of several links between two tables and another fits the question at least as well, the response carries the warning `ambiguous_join`, naming both.

## Measured result
`go test ./internal/retrieval -run TestGraphRecall -v`, 231 synthetic resources, lexical search, 8 tables. "Complete" means every table a correct query needs was included. The join questions were written before the graph code; the held-out ones were not used to choose limits or weights. Two bugs in relationship evidence, found by other tests, were fixed after they were first run; the counts did not change.

| Questions | Complete, search only | Complete, with graph | Mean schema bytes |
|---|---|---|---|
| Join, dev | 10/14 | 14/14 | 7,741 → 9,906 |
| Join, held-out | 11/16 | 14/16 | 9,064 → 11,107 |
| Phase 07 questions, dev | 15/20 | 18/20 | 6,220 → 8,917 |
| Phase 07 questions, held-out | 16/22 | 18/22 | 5,806 → 8,158 |

- More tables do not explain the gain: search alone stays at 11/16 and 16/22 with 12 tables.
- Expansion also pushed out a needed table for 2 of the 38 held-out questions at 8 tables; both numbers above are net.
- The phase 07 held-out misses were known when this was designed, so the last row is not blind evidence. The second row is.
- Same author, small synthetic schema: this is a regression test, not evidence for real schemas. No model was called, so the effect on **answers** is unmeasured.
- Graph work adds about 0.7 ms at 231 resources and 1.4 ms at 2,000 on a laptop.

## Consequences
- Expansion relies on declared keys. Databases without foreign keys get nothing until developers declare relationships in overrides.
- Relationship evidence is word overlap with key columns and descriptions. `created_by` does not match "author"; a description or a question to the user is needed.
- Ambiguity warnings cover links between the same two tables, not different routes through other tables. Those are offered to the model as alternatives.

## Changed in phase 19
The evaluation ([ADR 0025](0025-evaluation.md)) found gaps, and the prompt is now `intent/v4`:
- An ambiguous link is also marked when the question names one table and a name, such as a person's. Before, both tables had to be named.
- Evidence for a relationship also comes from the description of its key column, and "approved" matches `approver_id`. Words of the two tables' names are no evidence.

## Alternatives considered
| Option | Why not |
|---|---|
| Shortest path only | Picks reviews over orders in the fixture |
| Minimum connecting tree over all results | One weak search result would pull in unrelated bridges; connecting each result to the earlier ones degrades gradually |
| Gateway always asks when a join is ambiguous | Many such questions do not depend on the link; the warning is visible without blocking |
| Precomputed graph stored with the snapshot | Building takes about a millisecond, and a stored graph could outlive a permission change |
| Graph database | The graph has at most 2,000 nodes |
