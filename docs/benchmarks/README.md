# Benchmarks

Measured for phase 16 with [`scripts/bench.sh`](../../scripts/bench.sh). Raw results with every run: [`results/`](results). The decisions drawn from them are in [ADR 0024](../adr/0024-reliability-and-observability.md).

**Read them as this machine's numbers.** A laptop: 12th Gen Intel(R) Core(TM) i5-12450H, 12 threads, 15.3 GiB of memory, Linux 7.3.8-200.fc44.x86_64, go1.26.12, PostgreSQL 18.2 with pgvector 0.8.1 in a container with its default settings (128 MB of shared buffers). Clients, gateway and database share it. Everything ran three times, except the slowest case: the old search with 10,000 chunks ran once. `a–b` is the smallest and largest value of the three runs. Times are milliseconds.

| file | start | commit | load average, before → after |
|---|---|---|---|
| `cost.json` | 2026-12-21 19:20 UTC | `81f3721` | 6.41 4.85 4.21 → 3.38 4.88 4.50 |
| `vectors.json` | 2026-12-21 20:15 UTC | `c4c9125` | 1.34 2.58 2.51 → 1.70 1.78 1.95 |
| `pipeline.json` | 2026-12-21 20:33 UTC | `c4c9125` | 1.70 1.78 1.95 → 8.64 8.13 4.96 |
| `failures.json` | 2026-12-21 20:40 UTC | `c4c9125` | 8.64 8.13 4.96 → 2.14 5.68 4.47 |

`cost` ran while other builds and tests used the machine, the others almost alone. The clock speed changes with the load: a single client often waits longer than one of sixteen.

**Synthetic.** No customer data, no real model, no real embeddings. The vectors are random directions with 20 chunks near each. The model is a script that answers after 200 ms. What a real embedding server or model takes was not measured.

## Vector search
100,000 vectors of 768 dimensions in one table, in eight datasources. 200 questions per run, one at a time, each about something its datasource contains. The gateway asks for the best 40 of the chunks the caller may see. Recall compares with the exact answer. Only 20 chunks are really near a question, so ranks 21 to 40 are close to a tie: recall@10 says more than recall@40.

| chunks | method | p50 | p95 | p99 | recall@10 | recall@40 | too few rows |
|---|---|---|---|---|---|---|---|
| 500 | exact, before this phase | 24–27 | 46–48 | 78–101 | 1.000 | 1.000 |  |
| 500 | **exact, what the gateway does** | 2–6 | 15 | 15–18 | 1.000 | 1.000 |  |
| 500 | exact, without the list of allowed chunks | 1–2 | 2–13 | 2–15 | 1.000 | 1.000 |  |
| 500 | HNSW, all datasources in one index | 3–9 | 15–20 | 24–28 | 0.974 | 0.320 | 200 |
| 500 | the same, `iterative_scan = strict_order` | 45–46 | 61–85 | 70–118 | 1.000 | 0.868 |  |
| 500 | IVFFlat, 100 lists, 10 probes | 12–13 | 28–55 | 57–75 | 0.909 | 0.565 | 34 |
| 500 | the same, `iterative_scan = relaxed_order` | 13 | 39–66 | 59–82 | 0.909 | 0.580 |  |
| 2,000 | exact, before this phase | 98–109 | 116–143 | 149–195 | 1.000 | 1.000 |  |
| 2,000 | **exact, what the gateway does** | 8–9 | 39–47 | 51–56 | 1.000 | 1.000 |  |
| 2,000 | exact, without the list of allowed chunks | 5–6 | 14–27 | 33–37 | 1.000 | 1.000 |  |
| 2,000 | HNSW, all datasources in one index | 3–15 | 9–21 | 19–25 | 0.988 | 0.312 | 200 |
| 2,000 | the same, `iterative_scan = strict_order` | 33–37 | 65–77 | 98–110 | 1.000 | 0.846 |  |
| 2,000 | IVFFlat, 100 lists, 10 probes | 12–13 | 33–45 | 48–68 | 0.978 | 0.649 |  |
| 2,000 | the same, `iterative_scan = relaxed_order` | 12–13 | 28–67 | 49–75 | 0.978 | 0.649 |  |
| 10,000 | exact, before this phase | 503 | 544 | 585 | 1.000 | 1.000 |  |
| 10,000 | **exact, what the gateway does** | 39–46 | 91–107 | 114–132 | 1.000 | 1.000 |  |
| 10,000 | exact, without the list of allowed chunks | 25–28 | 47–58 | 78–113 | 1.000 | 1.000 |  |
| 10,000 | HNSW, all datasources in one index | 14–22 | 42–47 | 44–52 | 0.997 | 0.363 | 200 |
| 10,000 | the same, `iterative_scan = strict_order` | 16–18 | 53–75 | 63–93 | 1.000 | 0.782 |  |
| 10,000 | IVFFlat, 100 lists, 10 probes | 17–18 | 61–80 | 77–98 | 0.990 | 0.686 |  |
| 10,000 | the same, `iterative_scan = relaxed_order` | 16–20 | 70–79 | 84–96 | 0.990 | 0.686 |  |
| 50,000 | **exact, what the gateway does** | 332–348 | 400–412 | 428–448 | 1.000 | 1.000 |  |
| 50,000 | exact, without the list of allowed chunks | 181–195 | 216–231 | 259–279 | 1.000 | 1.000 |  |
| 50,000 | HNSW, all datasources in one index | 48–65 | 102–127 | 130–150 | 0.989 | 0.725 | 80 |
| 50,000 | the same, `iterative_scan = strict_order` | 39–55 | 103–117 | 128–160 | 0.989 | 0.829 |  |
| 50,000 | IVFFlat, 100 lists, 10 probes | 48–55 | 116–122 | 128–149 | 0.692 | 0.618 |  |
| 50,000 | the same, `iterative_scan = relaxed_order` | 43–53 | 103–115 | 135–150 | 0.692 | 0.618 |  |
| 50,000 | HNSW, for this datasource only | 39–52 | 100–119 | 114–144 | 1.000 | 0.870 |  |

"Too few rows" counts the questions out of 200 that got fewer than 40, because the index found neighbours that belong to other datasources.

| Index | Build | Size |
|---|---|---|
| hnsw m=16 ef_construction=64 | 49 s | 391 MiB |
| ivfflat lists=100 | 4.5 s | 391 MiB |
| hnsw for the largest datasource only | 29.4 s | 195 MiB |

The table itself has 414 MiB.

- **Found and fixed:** PostgreSQL parsed the question's vector again for every row. Parsing it once made the search 11 times faster with 2,000 and 10,000 chunks (p50).
- **Decision: exact search stays.** Up to 2,000 chunks it has a lower p50 than every index setting that returns all 40 rows, and it is always right. With 10,000 it takes 39–46 ms, against 16–18 ms for an HNSW index that keeps its recall@10.
- With 50,000 chunks, the most the gateway indexes, exact search takes about 340 ms and an index 39–55 ms at a recall@10 of 0.989 or better. Such a datasource could get an index of its own. That is left until somebody has one: pgvector needs an index per vector size, so per embedding model.
- With 10,000 chunks or more, 35 to 45% of the exact search is the list of allowed chunks. It is what keeps hidden and outdated metadata out.

## What every request loads
One client, 100 calls per run. `generate` loads schema and policy twice, before the model and after it, to notice changes.

| tables | columns | document | read policy, p50 | read snapshot, p50 | load everything, p50 / p95 |
|---|---|---|---|---|---|
| 6 | 37 | 16 KiB | 0.2 | 0.6–0.9 | 1.4–2.3 / 2.1–3.6 |
| 200 | 2,400 | 734 KiB | 0.1–0.2 | 15.8–17.1 | 33.9–41.7 / 40.4–55.7 |
| 1,000 | 12,000 | 3,674 KiB | 0.1–0.4 | 70.5–175.4 | 161.4–239.1 / 298.3–482.0 |
| 2,000 | 24,000 | 7,348 KiB | 0.1–0.3 | 175.8–187.1 | 376.4–427.8 / 511.9–563.4 |

| Other steps | p50 |
|---|---|
| embedding a question, built-in embedder | 0.00–0.02 |
| embedding a question, server that answers at once: the gateway's part only | 0.29–1.72 |
| search by words, 6 tables | 0.1–0.4 |
| search by words, 200 tables | 8.3–10.1 |

**Decision: no cache, and no Redis.** Reading the policy takes less than half a millisecond, so there is nothing to gain there, and a cached policy would delay a revocation. Loading the schema costs a question 3–5 ms with 6 tables and 70–80 ms with 200. With 1,000 tables it is 0.3–0.5 s and with 2,000 about 0.8 s. That is mostly the gateway decoding, checking and merging the document, not the database, so Redis would not remove it. ADR 0024 says when to look at this again and what a cache then has to respect.

## Load
32 tenants with a policy and the shop schema (6 tables). Every client sends its next request when it has the answer to the last one, for 5 seconds. Rate and concurrency limits off, metadata pool of 4 connections:

| request | clients | answers/s | p50 | p95 | p99 | peak memory, MiB | CPU cores |
|---|---|---|---|---|---|---|---|
| validate | 1 | 84–90 | 13 | 17–18 | 18–20 | 19–99 | 0.8–1.0 |
| validate | 16 | 2058–2541 | 6–7 | 7–9 | 10 | 28–50 | 5.5–6.0 |
| validate | 64 | 2251–2514 | 25–28 | 31–33 | 37–42 | 35–54 | 5.5–5.8 |
| validate | 256 | 2128–2249 | 112–123 | 139–141 | 143–155 | 63–79 | 5.4–5.8 |
| generate | 1 | 4 | 233–237 | 238–241 | 239–244 | 43–65 | 0.1 |
| generate | 16 | 62–64 | 246–254 | 273–284 | 287–298 | 42–44 | 1.7–1.8 |
| generate | 64 | 157–175 | 367–402 | 470–484 | 490–516 | 56–58 | 3.0–3.6 |
| generate | 256 | 379–390 | 643–672 | 810–927 | 821–945 | 104–114 | 4.0–4.5 |

The script's 200 ms are the floor of `generate`. The gateway had 18 MiB after its start. In all steps together there were 428,687 answers, 0 failed connections and 0 answers other than 200 or a wanted 503.

With the limits a gateway has by default (32 questions at once, 8 per tenant); refused clients try again after 100 ms:

| clients | answers/s | p50 | p95 | p99 | refused (503) | refusal p50 | refusal p99 |
|---|---|---|---|---|---|---|---|
| 1 | 4 | 236–237 | 241–243 | 242–251 | 0 |  |  |
| 16 | 60–63 | 252–256 | 289–297 | 299–337 | 0 |  |  |
| 64 | 96–99 | 323–338 | 374–400 | 412–426 | 1445–1455 | 4–5 | 30–40 |
| 256 | 92–93 | 350–359 | 396–518 | 405–527 | 9872–9984 | 9 | 52–83 |

With the limit, answers keep their speed under overload, and the rest is refused quickly.

More connections to the metadata store:

| request | clients | 4 connections: answers/s / p95 | 8 | 16 |
|---|---|---|---|---|
| validate | 256 | 2128–2249 / 139–141 | 2660–2734 / 100–103 | 2801–2892 / 94–98 |
| generate | 64 | 157–175 / 470–484 | 175–176 / 410–436 | 186–188 / 399–400 |
| generate | 256 | 379–390 / 810–927 | 551–602 / 560–585 | 605–659 / 454–545 |

**Decision: the default of 4 stays.** With at most 32 questions at once it is no bottleneck here. More than 100 clients without that limit gain from 8 (`QB_METADATA_MAX_CONNS`), little from 16.

**Cancellation.** 32 clients fill all places with slow questions; 10 more are refused (10, 10, 10 of 10 in the three runs). Then all 32 give up, and 32 new questions are sent. All of them were answered, the first try 1.0–3.9 ms after the clients had gone.

**Tokens.** The scripted provider counted 4,299 tokens in and 74 out for the question above, one token for every four bytes. A real model counts differently, and nothing here says what a question costs.

## Failures
| failure | phase | answers, 3 runs | p50 | slowest | `Retry-After` |
|---|---|---|---|---|---|
| model provider outage | before | 60 × 200 | 29–33 | 39–47 |  |
| model provider outage | first questions | 15 × 503 engine_unavailable | 17–23 | 1006–1116 | 3 |
| model provider outage | circuit open | 600 × 503 engine_unavailable | 4–7 | 36–82 | 2, 3 |
| model provider outage | open: validate still works | 150 × 200 | 3 | 5–6 |  |
| model provider outage | still down after the cooldown | 60 × 503 engine_unavailable | 19 | 46–489 | 3 |
| model provider outage | provider is back | 60 × 200 | 20–34 | 39–42 |  |
| metadata store frozen | during | 48 × 503 service_unavailable | 5004–5006 | 5005–5008 | 1 |
| metadata store frozen | after | 150 × 200 | 3–21 | 9–73 |  |
| metadata store stopped | during | 150 × 503 service_unavailable | 0–4 | 1–6 | 1 |
| metadata store stopped | during: readiness | 15 × 503 | 0–1 | 0–1 |  |
| metadata store stopped | after | 150 × 200 | 4–20 | 52–73 |  |
| metadata pool exhausted | during | 192 × 503 service_unavailable | 5009–5016 | 5011–5025 | 1 |
| metadata pool exhausted | right after | 192 × 200 | 32–40 | 101–122 |  |
| slow clients | 200 connections, unfinished headers: other clients | 600 × 200 | 6–7 | 33–36 |  |
| slow clients | 200 connections, unfinished headers: time until closed | 600 × 400 Bad Request | 5001–5012 | 5005–5024 |  |
| slow clients | 200 connections, unfinished body: other clients | 600 × 200 | 6–9 | 29–31 |  |
| slow clients | 200 connections, unfinished body: time until closed | 600 × 400 Bad Request | 15001–15004 | 15009–15013 |  |

The first failing question waits for its two retries. The fifth failed call in a row opens the circuit, here within the second question. In these runs the cooldown is 3 seconds instead of 30. "Slowest" while the provider is still down is the one question that finds out.
