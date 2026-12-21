# EFL — Enterprise Filter Language, version 1

EFL is a small text language for filtering one collection of records, like those found in many in-house search and reporting services. It is QueryBridge's complete example of a custom DSL: grammar, parser, checker and compiler are in [`internal/efl`](../../internal/efl). Kind `efl`, dialect `efl/1`.

```
FIND shop.orders SHOW id, total_amount AS total
WHERE tenant_id = :1 AND (status IN (:2, :3) OR NOT total_amount > :4)
ORDER BY placed_at DESC EMPTY LAST LIMIT 50
```

EFL is not a product. No server for it is included; the integration tests evaluate it with a small interpreter. Your service would use `efl.Parse` and `efl.Check`.

## Grammar
EBNF. Quoted words are keywords, always upper case.

```ebnf
statement = "FIND" name "." name
            "SHOW" output { "," output }
            [ "WHERE" or ]
            [ "ORDER" "BY" key { "," key } ]
            "LIMIT" number [ "OFFSET" number ] ;
output    = name [ "AS" name ] ;
key       = name [ "ASC" | "DESC" ] [ "EMPTY" ( "FIRST" | "LAST" ) ] ;
or        = and { "OR" and } ;
and       = unary { "AND" unary } ;
unary     = "NOT" unary | "(" or ")" | test ;
test      = name ( "=" | "!=" | "<" | "<=" | ">" | ">=" ) param
          | name ( "CONTAINS" | "STARTS" "WITH" | "ENDS" "WITH" ) param
          | name [ "NOT" ] "IN" "(" param { "," param } ")"
          | name "IS" [ "NOT" ] "EMPTY" ;
param     = ":" number ;
name      = bare | quoted ;
bare      = ( "a".."z" | "_" ) { "a".."z" | "_" | digit } ;
quoted    = "`" { character | "``" } "`" ;
number    = digit { digit } ;
digit     = "0".."9" ;
```

- Space, tab and line breaks separate tokens. Two words, names, numbers or parameters in a row need one: `LIMIT50` is an error.
- A quoted name is not empty and has no control characters. Two backquotes inside it stand for one. Bare names are lower case, so they are never keywords.
- Numbers have no leading zeros.
- **There are no literals.** `status = 'paid'` is a syntax error. Values are always parameters.

## Meaning
- An empty (null) field fails every test except `IS EMPTY`. `NOT` turns that around: `NOT status = :1` finds empty fields, `status != :1` does not. These are the [IR's null rules](../ir/README.md#null-semantics).
- `NOT` binds tighter than `AND`, and `AND` tighter than `OR`.
- `CONTAINS`, `STARTS WITH` and `ENDS WITH` ignore case and match the value literally; there are no wildcards. `=` is case-sensitive.
- Empty fields sort last unless the key says `EMPTY FIRST`. `ASC` is the default.
- Without `ORDER BY` the order is not defined.

## Types
| Registry category | Parameter type | Operators besides `=`, `!=`, `IN`, `EMPTY` | Sort |
|---|---|---|---|
| `integer`, `decimal`, `float` | `integer`, `decimal` (text), `float` | `<` `<=` `>` `>=` | yes |
| `date`, `timestamptz` | `date`, `datetime` (RFC 3339 text, UTC) | `<` `<=` `>` `>=` | yes |
| `text` | `text` | `CONTAINS`, `STARTS WITH`, `ENDS WITH` | yes |
| `enum` | `text` | see the note | no |
| `boolean` | `boolean` | none | yes |

`efl.Check` enforces the table: known fields, a matching parameter type, no duplicate output, and no unused or unbound parameter. For `enum` fields it also accepts the text matches, but the IR does not offer them, so the compiler never writes them.

## Limits
256 KiB of text, conditions nested 32 deep, 10,000 parameters, limit 1 to 1000, offset up to 10,000. Longer or deeper statements are refused, not cut.

## What the adapter supports
Row queries on one resource with filters, sorting and paging. Joins, `exists`, aggregates, case-sensitive matching, arrays and other types are refused with `unsupported_by_adapter`.

The compiler parses and checks its own output before returning it. Text that EFL would not accept is therefore an error in the gateway, not in your service.

`go test ./internal/efl -run '^$' -fuzz FuzzParse -fuzztime 60s` checks that every accepted statement parses again to the same statement.
