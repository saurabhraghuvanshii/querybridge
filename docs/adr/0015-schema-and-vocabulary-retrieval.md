# ADR 0015 — Schema and vocabulary retrieval: content-addressed embeddings, exact, lexical and vector search

Status: proposed (phase 07). Extends [ADR 0014](0014-llm-intent-pipeline.md): the complete schema is still the baseline for small schemas, and the prompt becomes `intent/v2`. Extended by [ADR 0016](0016-graph-schema-retrieval.md), which adds the tables that connect the search results.

## Context
Phase 06 sends the complete effective schema with every question. A schema over the prompt budget fails with 422, and everything below it is paid for on every question. The model also cannot know that "called off" means `status = 'cancelled'`.

The index that solves this must not become a way around permissions: a column hidden or deleted a minute ago must not come back from an old index. Search must also keep working when the embedding service does not.

The owner decided two points:
- embeddings come from an OpenAI-compatible endpoint, with a built-in offline embedder for tests;
- vocabulary is enum labels plus terms developers register. **The gateway never reads customer rows.**

## Decision
**Chunks.** Each resource gives overlapping description windows (60 words, 15 overlap) and column-list windows (16 columns, 4 overlap). Each column and each vocabulary value gives one chunk.

**Content-addressed embeddings.**
- A vector is stored under `(tenant, datasource, embedder ID, sha256 of the embedded text)`. The text itself is not stored.
- Each question renders the chunks of its **own current effective schema** and searches only those hashes. The filter is applied in SQL before ranking.
- Hidden, deleted, renamed or edited metadata therefore cannot match, whatever the index contains. New metadata is found lexically until the next refresh, and the response carries `search_index_stale`.
- The embedder ID includes provider, model and dimensions, so vectors from different models are never compared.

**Search.** Three rankings of up to 40 candidates are merged with reciprocal rank fusion (k = 60):
1. exact phrases (names, synonyms, values, aliases);
2. BM25 in memory over weighted fields;
3. cosine similarity in pgvector.

A resource scores the sum of its best three chunks. Values of three characters or fewer must match case-sensitively, so "show us orders" does not mean the country `US`.

**Vocabulary.** `PUT /v1/datasources/{id}/vocabulary` registers values and aliases per column. Every entry has a canonical ID derived from resource, column and value; a registered term and the same enum label are one entry. Terms the current schema does not support are kept, reported in `issues` and not used. The tenant column never has entries.

**Refresh** is explicit (`POST /v1/datasources/{id}/search-index/refresh`).
- It embeds only missing chunks and stores each batch, so an interrupted refresh resumes.
- Publishing locks the datasource, checks that schema, overrides, vocabulary and tenant column have not changed since they were read, deletes unused vectors and records the state in one transaction.
- At most two refreshes run at once, with at most 50,000 chunks each.

**When the schema is selected (`QB_RETRIEVAL`).**

| Mode | Behaviour |
|---|---|
| `auto` (default) | Sends the whole schema up to `QB_RETRIEVAL_FULL_SCHEMA_BYTES` (64 KiB); selects above that, or when the prompt is over budget |
| `always` | Always selects |
| `off` | Phase 06 behaviour |

- A selection has at most 8 resources with 40 columns each and shrinks until the prompt fits.
- If nothing matches the question, the answer is 422 `question_unsupported` without a model call. This only happens with lexical search: vector search always ranks something. **Changed in phase 19:** the model gets an overview of names and descriptions, without columns, and can ask back; only a caller who may see nothing is refused without a call.
- Generated IR is still validated against the **full** effective schema. Retrieval decides relevance, not access.

**Failure.** At question time the embedder gets one attempt of 3 s. If it fails, the search is lexical and the response carries `retrieval_degraded`. A failed refresh returns 502 `embedding_failed` and keeps the published index.

**Egress approval.** `QB_EMBED_PROVIDER` defaults to `none` (lexical only). Any URL that is not loopback needs `QB_EMBED_ALLOW_EXTERNAL=true`, because metadata, vocabulary and questions are sent there. Plain http is allowed only for loopback.

## Measured result
`go test ./internal/retrieval -run TestRecall -v`: 231 synthetic resources (51 hand-written, 180 generated distractors) and 42 questions, written before the ranking code. Top 8 resources, weights not tuned after the first run. Held-out split (22 questions):

| Prompt | Resource recall | Column recall | Questions with every needed resource | Mean schema bytes |
|---|---|---|---|---|
| Full schema | 31/31 by definition | 34/34 | 22/22 | 353,148 (over the default budget: 422) |
| Lexical | 24/31 (0.77) | 29/34 (0.85) | 16/22 | 6,003 |
| Lexical + offline embedder | 24/31 (0.77) | 30/34 (0.88) | 16/22 | 12,027 |

What this does and does not show:
- Selection cuts the schema part of the prompt by over 95%, but about one question in four misses a resource it needs. That is why `auto` keeps small schemas whole.
- The misses are join tables the question never names (graph expansion, phase 08) and paraphrases such as "people who quit".
- The offline embedder compares spelling, not meaning. **Recall with a real embedding model is unmeasured.**
- The fixture is small and written by the same author as the code. It is a regression test, not evidence of quality on real schemas.

## Consequences
- pgvector must be usable by the metadata role; migration 0004 fails with a clear message otherwise.
- Vector search is an exact scan over one datasource. Approximate indexes filter after finding neighbours and would lose matches. Lexical search takes about 20 ms at 231 resources and 93 ms at 2,000 on a laptop.
- Refresh is manual. Nothing refreshes the index when a schema or vocabulary changes; the warning says so.
- Stemming and stopwords are English only.
- `intent/v2` changes the prompt for every request, including small schemas.

## Alternatives considered
| Option | Why not |
|---|---|
| Vectors keyed by object ID with a snapshot version | Permission and staleness checks become a separate step that can be forgotten; content hashes make them the same step |
| Approximate index (HNSW) | Recall loss under filtering, for a corpus small enough to scan |
| PostgreSQL full-text search | Needs the text stored and kept in sync; BM25 over the request's own schema cannot be stale |
| Sampling distinct values from customer tables | Reads customer rows; rejected by the owner decision |
| Failing the question when embeddings fail | Lexical results are useful, and the warning keeps the degradation visible |
| Refreshing automatically on every change | Hides cost and egress behind unrelated calls; can be added on top of the explicit endpoint |
