# Data tables

A [data model](DATA-MODELS.md) can become a table in your own database, and rows that fit the model
can be saved to it by key. With these nodes one workflow downloads a file, reads it, checks each row,
creates the table and saves the rows, and can run again without repeating any. See
[ADR-0086](adr/0086-tables-from-data-models.md), [ADR-0087](adr/0087-query-data-tables.md) and
[ADR-0088](adr/0088-graphql-over-data-tables.md) for the reasons behind the design.

Tables live in the database of the credential you give, on MySQL or PostgreSQL, never in the engine's
own. The database user needs rights to create tables for `create-table`, and only to read and write
rows for `save-rows` and `load-rows`. Reading needs no more than `SELECT`. Set `readOnly` in the credential to refuse
the nodes that write.

| Function | What it does |
| --- | --- |
| `fuse/pkg/sql/create-table` | Makes the table of a data model, or says what an existing one lacks |
| `fuse/pkg/sql/save-rows` | Inserts rows whose key is new and updates the others |
| `fuse/pkg/sql/load-rows` | Does the same with a file of rows of any size, in batches |
| `fuse/pkg/sql/find-rows` | Reads the rows that fit a filter, page by page |

They take `driver`, `dsn`, `timeout` and `readOnly` as [the other SQL nodes](packages/sql.md#inputs), and:

| Input | Type | Notes |
| --- | --- | --- |
| `table` | string | `products`, or `sales.products`. Letters, digits and `_`. It must be written in the schema, not come from the flow |
| `dataModel` | string | `product` for its latest version, or `product@2` |
| `key` | list | Fields that identify a row, such as `["code", "validFrom"]`. They must be required and not accept null, and text needs a `maxLength` |

## create-table

| Input | Notes |
| --- | --- |
| `onChange` | What to do when the table exists but lacks fields of the model: `fail` (default) or `add` the columns |
| `dryRun` | Only return the statements |

Output: `created`, `changes` (what an existing table lacks) and `statements`.

It never drops or changes a column. When a column has another type, is too short, or no unique index
covers the key, the node fails and names each difference, so you can decide what to do with the data.
An added column accepts null, because the rows already there have no value for it. On MySQL each
statement takes effect at once, so a failure in the middle keeps the ones before it. Run the node
again to go on.

| In the model | MySQL | PostgreSQL |
| --- | --- | --- |
| `integer` | `BIGINT` | `BIGINT` |
| `number` | `DOUBLE` | `DOUBLE PRECISION` |
| `boolean` | `TINYINT(1)` | `BOOLEAN` |
| `string` with `maxLength` up to 1000, or `enum` | `VARCHAR(n)` | `VARCHAR(n)` |
| Other `string` | `LONGTEXT` | `TEXT` |
| `string`, format `date` | `DATE` | `DATE` |
| `string`, format `date-time` | `DATETIME(6)`, in UTC | `TIMESTAMPTZ` |
| `string`, format `uuid` | `CHAR(36)` | `UUID` |
| Exact number: pattern `^-?[0-9]{1,8}(\.[0-9]{1,2})?$` | `DECIMAL(10,2)` | `DECIMAL(10,2)` |
| Exact number of any size: pattern `^-?[0-9]+(\.[0-9]+)?$` | `DECIMAL(38,10)` | `NUMERIC` |

- Every table has an `id` that the database numbers, and a unique index on the key. When the key is
  only a whole number called `id`, that is the table's id.
- An object inside the object becomes columns: `address.city` is `address_city`.
- A list becomes a table of its own, such as `products_tags`, with the id of the row (`products_id`),
  the `position` and one row for each item. A list of plain values has the column `value`. A list
  inside another list is refused.
- A field with the name of a column the table adds, such as `id`, gets a `_` at its end: `id_`.
- Each field needs one type. An object without properties, or a field that may be text or a number,
  is refused.

## save-rows

Give `rows`, a list of up to 100,000 objects. The output is `count`.

- Every row is checked first. If one does not fit the model, has a field the model does not know, or
  has the same key as another, nothing is saved and the error names the row. To save the good rows
  and look at the others, put [`data/validate`](packages/data.md#validate) with `onError: "skip"`
  before it.
- All rows are saved in one transaction.
- A saved row replaces the one with its key. A field that is missing becomes null, and the items of
  its lists are replaced. Rows that are not in the list stay as they are.
- Values are read as in [SQL rows](DATA-MODELS.md#map-rows-to-objects): the text of a CSV becomes a
  number, date or boolean when the model asks for one.
- The table must have a unique index on exactly the fields of `key`, as `create-table` makes. Text in
  such a key tells upper from lower case and accents apart.

## load-rows

Saves millions of rows without holding them in memory. Give `rowsFile`, the output of `sql/query` or
`sheet/csv-read` with [`output: file`](packages/sql.md#large-results). The output is `count`. Without
`dataModel` it uses the one in `rowsFile`, if the query had one.

It follows the rules of `save-rows`, with these differences:

- Rows are saved in batches of up to 500 rows or 4 MiB, each in its own transaction. Whoever reads the
  table can see a load that is not done. `timeout` is the time of one batch, and a load has up to 12 hours.
- When a row does not fit the model, the load stops and the error has its line. The batches before it stay
  saved. After you fix the file, load it again: rows already saved are updated, not repeated.
- When a key appears twice in the file, the last row wins.
- After a failure or a restart, a retry of the node goes on from the last mark, which is written every five
  seconds. The rows after the mark are saved again, with the same result.
- Cancelling the workflow does not stop a load that is already running.

| Node | Main inputs |
| --- | --- |
| `http/download` | `url`, `file: "customers.csv"`, `maxBytes: 5000000000` |
| `sheet/csv-read` | `file`, `output: "file"` |
| `sql/create-table` | `table: "customers"`, `dataModel: "customer"`, `key: ["id"]` |
| `sql/load-rows` | the same, and `rowsFile` from `csv-read` |

The column names of the CSV must be the fields of the data model.

## Example: a table of codes from a file

This model says what a row is:

```json
{
  "type": "object",
  "required": ["code", "description", "validFrom"],
  "properties": {
    "code": { "type": "string", "pattern": "^[0-9]{8}$", "maxLength": 8 },
    "description": { "type": "string", "maxLength": 500 },
    "rate": { "type": ["string", "null"], "pattern": "^-?[0-9]{1,3}(\\.[0-9]{1,2})?$" },
    "validFrom": { "type": "string", "format": "date" }
  }
}
```

The workflow runs these nodes one after the other:

| Node | Main inputs |
| --- | --- |
| `http/download` | `url`, `file: "codes.csv"` |
| `sheet/csv-read` | `file`, `delimiter: ";"` |
| `data/map` | `items` from `csv-read`, `keep: false`, `fields: {"code": "replace(item.code, '.', '')", "description": "item.description", "rate": "replace(item.rate, ',', '.')", "validFrom": "item.valid_from"}` |
| `data/validate` | `items`, `dataModel: "tariff-code"`, `shape: true`, `onError: "skip"` |
| `sql/create-table` | `table: "tariff_codes"`, `dataModel`, `key: ["code", "validFrom"]` |
| `sql/save-rows` | the same, and `rows` from `data/validate` |

`errors` of `data/validate` lists the rows left out. With `validFrom` in the key, a new rate is a new
row and the old one stays, so you can tell what was valid on a day.

To look a code up, use [`sql/find-rows`](#find-rows) in another workflow, or [the API](#query-rows).

## Query rows

Rows can be read over HTTP once the table is saved as a data table. This says where it is and does not
make or change the table:

```bash
curl -X PUT http://localhost:9090/v1/data-tables/tariff-codes \
  -H "Authorization: Bearer $FUSE_API_KEY" -H "Content-Type: application/json" \
  -d '{
    "dataModel": "tariff-code",
    "table": "tariff_codes",
    "key": ["code", "validFrom"],
    "driver": "mysql",
    "credential": "catalog"
  }'
```

`credential` names a stored credential with the connection string in its `dsn` field (`catalog.url` for
another field), or use `secret`. `environment` says where to read it from. Then ask for rows:

```bash
curl -X POST http://localhost:9090/v1/data-tables/tariff-codes/query \
  -H "Authorization: Bearer $FUSE_API_KEY" -H "Content-Type: application/json" \
  -d '{
    "where": {
      "validFrom": { "lte": "2026-12-31" },
      "or": [
        { "code": { "startsWith": "8471" } },
        { "description": { "containsIgnoreCase": "notebook" }, "rate": { "gt": "5" } }
      ]
    },
    "select": ["code", "description", "rate"],
    "sort": [{ "field": "rate", "desc": true }],
    "limit": 50
  }'
```

```json
{
  "rows": [{ "code": "84713012", "description": "Notebook", "rate": "12.50" }],
  "nextCursor": "eyJzIjoi..."
}
```

| Call | What it does |
| --- | --- |
| `GET /v1/data-tables` | Lists the data tables |
| `GET /v1/data-tables/{table}` | Returns one |
| `PUT /v1/data-tables/{table}` | Saves one, or replaces it |
| `DELETE /v1/data-tables/{table}` | Takes it off the list. The table in the database stays |
| `POST /v1/data-tables/{table}/query` | Reads rows |
| `QUERY /v1/data-tables/{table}/query` | The same, with the HTTP `QUERY` method |

A query needs an API key with the `read` scope, and saving a data table needs `write`.

### POST or QUERY

Both take the same body and give the same answer. `QUERY`
([RFC 10008](https://www.rfc-editor.org/rfc/rfc10008.html)) tells clients and proxies that the request
only reads, so it is safe to send again. Use `POST` when something on the way does not know `QUERY`.
`QUERY` needs the header `Content-Type: application/json`.

```bash
curl -X QUERY http://localhost:9090/v1/data-tables/tariff-codes/query \
  -H "Authorization: Bearer $FUSE_API_KEY" -H "Content-Type: application/json" \
  -d '{"where": {"code": "84713012"}}'
```

### The body

| Field | Notes |
| --- | --- |
| `where` | The filter. Every row when it is missing |
| `select` | Fields, objects (`address`) and lists (`tags`) to return. All of them when it is missing |
| `sort` | List of `{"field": "rate", "desc": true}`, up to 10. The key comes last by itself, so the order is always the same. Rows without a value are last |
| `limit` | Rows of a page: 100, up to 1,000 |
| `cursor` | `nextCursor` of the page before, with the same `where` and `sort`. There is no `nextCursor` on the last page |
| `total` | `true` also counts all rows that fit, which takes longer on a large table |

### Filters

A filter names fields of the data model. All its entries must fit. `{"code": "84713012"}` is short for
`{"code": {"eq": "84713012"}}`, and a field may have more than one operator:
`{"rate": {"gte": "5", "lt": "10"}}`.

| Operator | Fits when the value |
| --- | --- |
| `eq`, `ne` | is, or is not, the one given. `null` works too |
| `in`, `notIn` | is, or is not, in the list |
| `gt`, `gte`, `lt`, `lte` | is greater, greater or equal, less, or less or equal |
| `startsWith`, `endsWith`, `contains` | has the text at its start, at its end or anywhere |
| `containsIgnoreCase` | has the text anywhere, in upper or lower case |
| `isNull` | is null (`true`) or is not (`false`) |

| Group | Fits when |
| --- | --- |
| `"and": [...]` | all filters of the list fit |
| `"or": [...]` | at least one fits |
| `"not": {...}` | the filter does not fit |
| `"tags": {"some": {"eq": "new"}}` | an item of the list fits. For a list of objects: `"prices": {"some": {"amount": {"gt": 10}}}` |

- A field of an object is `{"address.city": "Rome"}` or `{"address": {"city": "Rome"}}`.
- Dates are `2026-12-31`, and dates with a time are `2026-12-31T10:00:00Z`. Exact numbers may be text or
  numbers. Write whole numbers of more than 15 digits as text if your client rounds them.
- `not`, `ne` and `notIn` also return the rows without a value, which SQL would leave out.
- `startsWith` can use an index. `contains` and `endsWith` read the whole table.
- Whether `eq`, `contains` and the others tell upper from lower case is up to the database: text in the
  key does, other text does on PostgreSQL and usually does not on MySQL.
- A filter holds up to 500 conditions and 5,000 values.
- A field called `and`, `or` or `not` cannot be filtered.

### Rows

Rows are objects of the data model, with nested objects and lists, and dates with a time in UTC. A value
that is null in the database is left out when the model does not accept null, and so is an object
without any value.

### Errors

| Status | When |
| --- | --- |
| `400` | The body is not JSON or has an unknown field, or `QUERY` came without a `Content-Type` |
| `404` | No data table has the name |
| `409` | The data table cannot be used as it is set up: its model or credential is gone, for example |
| `415` | `QUERY` came with a body that is not JSON |
| `422` | The filter, sort or page is wrong. The message names the field |
| `502` | The database failed or took more than 30 seconds. The log of the server says why |

## GraphQL

`POST /v1/graphql` reads the same data tables with GraphQL. Use it to read more than one table in a
request, or with tools that make typed code from a schema. It only reads: there are no mutations.

```graphql
query Codes($where: TariffCodesWhere) {
  tariffCodes(where: $where, sort: [{ field: rate, desc: true }], limit: 50) {
    rows { code description rate }
    nextCursor
    total
  }
}
```

```bash
curl -X POST http://localhost:9090/v1/graphql \
  -H "Authorization: Bearer $FUSE_API_KEY" -H "Content-Type: application/json" \
  -d '{
    "query": "query Codes($where: TariffCodesWhere) { tariffCodes(where: $where) { rows { code rate } } }",
    "variables": { "where": { "code": { "startsWith": "8471" } } }
  }'
```

- Each data table is a field: `tariff-codes` is `tariffCodes`. The schema follows the tables and their
  data models at once, and any GraphQL client can read it with introspection.
- `where`, `sort`, `limit` and `cursor` work as [above](#filters), with these differences: a condition
  always names its operator (`{code: {eq: "84713012"}}`), a field inside an object is nested in `where`
  and joined with `_` in `sort` (`address_city`), and a null value is asked for with `isNull`.
- Only the fields in the query are read, and rows are counted only when it asks for `total`.
- Whole numbers have the type `Long`, and exact numbers, dates and UUIDs are text with a type of their
  own. A character that GraphQL does not allow in a name becomes `_`: `valid-from` is `valid_from`.
- A null inside a filter is refused, in the query or in its variables. GraphQL would leave the
  condition out, and the answer would have rows nobody asked for.
- The HTTP `QUERY` method works too, and the API key needs only the `read` scope.
- A request reads up to 10 tables in 30 seconds. Its query has up to 20,000 bytes, 2,000 fields and 50
  levels. Put long lists in variables.
- A data table that cannot be used as it is set up is left out of the schema, and the log of the server
  says why.

The answer has the status `200`, and an error of a table is in `errors` with a code in `extensions`:
`INVALID_QUERY`, `DATA_TABLE_SETUP` or `DATABASE_ERROR`. A request that is refused before any table is
read, such as one with an unknown field, has the status `400`.

## find-rows

Reads rows inside a workflow. It takes `where`, `select`, `sort`, `limit`, `cursor` and `total` as in
[the body](#the-body) of the API, and no data table has to be saved. The output has `rows`, `count`,
`nextCursor` and `total`.

`where` can come from the flow, since its values are always bound and its fields are checked against the
model. Build it with [`data/map`](packages/data.md) when part of it is fixed.

## Agents

Over [MCP](API.md#mcp-server), `list_data_tables` and `query_data_table` read the tables you saved, and
`upsert_data_table` saves one.
