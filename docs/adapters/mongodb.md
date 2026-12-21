# MongoDB adapter

Kind `mongodb`, dialect `mongodb`. It compiles to an aggregation pipeline for **MongoDB 5.0 or later** and was tested on 7.0.43 only. The gateway never connects to MongoDB; your application runs the command.

## Mapping
A resource `shop.orders` is the collection `orders` in the database `shop`. A column is the top-level field of the same name. Upload the schema as a snapshot. MongoDB does not enforce it, so **the stored BSON types must match this table**:

| Registry category | BSON type | Notes |
|---|---|---|
| `integer` | int, long | |
| `decimal` | decimal128 | at most 34 digits |
| `float` | double | |
| `text` | string | |
| `boolean` | bool | |
| `timestamptz` | date | milliseconds; finer values in a query are refused |
| `enum` | string | cannot be sorted, and has no min or max: labels would sort alphabetically, not in declared order |

A field of another type does not cause an error. MongoDB compares across types, so the query would silently give wrong results.

Refused with `unsupported_by_adapter`: `date`, `timestamp` without zone, `time`, `interval`, `uuid`, `json`, `binary`, arrays, relationships between databases, collection names containing `$`, and field names that start with `$` or `__qb_` or contain a dot.

## Output
```json
{"database": "shop", "collection": "orders", "pipeline": [
  {"$match": {"$expr": {"$eq": ["$tenant_id", "$$p1"]}}},
  {"$match": {"$expr": {"$eq": ["$status", "$$p2"]}}},
  {"$limit": 50},
  {"$project": {"_id": 0, "id": {"$ifNull": ["$id", null]}}}
]}
```
Keep the key order when you process the text; it decides the sort priority in `$sort`.

## Binding
Values are the variables `$$p1`, `$$p2`, … of the command's `let`. MongoDB evaluates `let` values **as expressions**. If a user searches for `$email` and the value goes in as it is, the query reads the field `email`. Every value must therefore be wrapped in `$literal`. Use the helper:

```ts
import { mongoCommand } from "@querybridge/sdk";
import { EJSON } from "bson";

const { database, command } = mongoCommand(response.query);
const result = await client.db(database).command(EJSON.deserialize(command));
```
In Go it is `mongodb.Bind`. Parameter types are `long`, `double`, `decimal`, `date`, `string` and `bool`. The SDK helper throws a `RangeError` for integers above 2^53, because `JSON.parse` has already rounded them.

Run the command with a user that has only the `read` role on that database.

## How it keeps the IR's meaning
- **Nulls.** MongoDB sorts null and missing below every value, so `null < 5` is true. Comparisons where that matters are guarded. A missing field is treated as null and returned as null.
- **Tenant.** The first stage of the pipeline and of every `$lookup` compares the tenant column with `$$p1`.
- **Joins.** A to-one step needs a primary or unique key on the target in the snapshot; otherwise the query is refused with `unsafe_join`. A foreign key alone is not enough, since MongoDB has none.
- **Exact sums.** Integers are summed as decimals, so they cannot overflow into doubles.
- **Aggregates without groups** return one row even when nothing matches.
- **Text search** escapes the value, so it is never a pattern.
- Only `$match`, `$lookup`, `$set`, `$unset`, `$group`, `$facet`, `$replaceWith`, `$sort`, `$skip`, `$limit` and `$project` are produced.

## Known differences from PostgreSQL
- **Text order** is by byte value. PostgreSQL uses the database's collation, so `order_by`, `min` and `max` on text can differ.
- **Averages** of decimals have 34 digits; PostgreSQL rounds to about 16 significant ones.
- **NaN** sorts below all numbers; in PostgreSQL it sorts above them.
- **Case-insensitive** matching of characters outside ASCII follows each system's own rules.
- **Performance.** Conditions use `$expr`. MongoDB can use indexes for some of these comparisons, but not for `$in` or regular expressions, and no plans were measured. Index the tenant column and the join keys.
