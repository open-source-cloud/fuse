# Data models

A data model is a named, versioned [JSON Schema](https://json-schema.org) saved in the engine. It
says what an object looks like once, and workflows use it by name to check data and to turn SQL rows
into objects. See [ADR-0060](adr/0060-data-models.md) for the reasons behind the design.

## Save a model

```bash
curl -X PUT http://localhost:9090/v1/data-models/customer \
  -H 'Content-Type: application/json' \
  -d '{
    "title": "Customer",
    "type": "object",
    "required": ["id", "name"],
    "properties": {
      "id": { "type": "integer" },
      "name": { "type": "string" },
      "active": { "type": "boolean" },
      "address": { "$ref": "#/$defs/address" }
    },
    "$defs": {
      "address": { "type": ["object", "null"], "properties": { "city": { "type": "string" } } }
    }
  }'
```

The answer has the model and `created`. Each save makes the next version. Saving the schema that is
already the latest makes none, and `created` is false. A version never changes.

| Reference | Meaning |
| --- | --- |
| `customer` | The latest version, looked up each time a node runs |
| `customer@2` | Always version 2 |

Names have lower case letters, digits, `-`, `_` and `.`. A schema has up to 1 MiB.

| Call | What it does |
| --- | --- |
| `GET /v1/data-models` | Lists the latest version of each model, without the schemas |
| `GET /v1/data-models/{model}` | Returns a model. Accepts `customer@2` |
| `PUT /v1/data-models/{model}` | Saves the JSON Schema in the body as the next version |
| `DELETE /v1/data-models/{model}` | Deletes the model with all its versions. Nodes that use it fail from then on |
| `GET /v1/data-models/{model}/versions` | Lists the versions, newest first |
| `POST /v1/data-models/{model}/from-sql` | Makes the model from a table or query |

The [MCP server](API.md#mcp-server) has the same as tools, except deleting.

### Models inside models

A `$ref` may name another model: `{ "$ref": "fuse://data-models/address" }`, or
`fuse://data-models/address@2` for one version. The model must exist when you save. The engine never
downloads a schema, so any other address is refused.

### What is checked

Schemas follow drafts 2020-12 and draft 7, as read by
[google/jsonschema-go](https://github.com/google/jsonschema-go). `format` is not checked: use
`pattern` when the format of a text matters.

## Make a model from SQL

```bash
curl -X POST http://localhost:9090/v1/data-models/customer/from-sql \
  -H 'Content-Type: application/json' \
  -d '{ "driver": "mysql", "credential": "erp", "table": "customers" }'
```

| Field | Notes |
| --- | --- |
| `driver` | `postgres` (default) or `mysql` |
| `credential` | Stored credential whose `dsn` field is the connection string. Write `erp.url` for another field |
| `secret` | Instead of `credential`: a stored secret that is the connection string |
| `environment` | Where the credential or secret is read, default the engine's environment |
| `table` | A table or view, with its schema if needed: `sales.orders` |
| `sql`, `args` | Instead of `table`: a read query and its bound values |
| `dryRun` | Returns the schema without saving it |

It follows the rules of [`sql/query`](packages/sql.md#safety): one statement that only reads, and
never the engine's own database. `table` is only looked up in the catalog, as a bound value. For
`sql`, Postgres prepares the query without running it, and MySQL runs it in a read-only transaction
with a limit of zero rows (a `LIMIT` of its own counts instead). Both have 30 seconds, and the answer
never has data of the table.

| Column | JSON Schema |
| --- | --- |
| Whole numbers | `integer`, from 0 when unsigned |
| `DECIMAL`, `NUMERIC` | `string` with a pattern that keeps its size, so no digit is lost. Change it to `number` if you prefer |
| `FLOAT`, `DOUBLE`, `REAL` | `number` |
| `BOOLEAN`, MySQL `TINYINT(1)` and `BIT(1)` | `boolean` |
| `DATE` | `string`, format `date` |
| `DATETIME`, `TIMESTAMP` | `string`, format `date-time` |
| `ENUM` | `string` with its values in `enum` |
| `JSON`, `JSONB` | `object` or `array` |
| Postgres arrays | `array` |
| `CHAR(n)`, `VARCHAR(n)` | `string` with `maxLength` |
| Everything else | `string` |

A column that allows null also accepts `null`. Every column is required, since a row always has them
all. Comments of the table and columns become descriptions.

A query says less about its columns than a table does: there are no sizes, enum values or comments,
MySQL `TINYINT(1)` is an `integer`, and on Postgres every column accepts `null`. Edit the schema
and save it when that matters. Running `from-sql` again saves the generated schema over your edits,
as a new version: use `dryRun` to compare first.

## Map rows to objects

Give [`sql/query`](packages/sql.md) a `dataModel`. The names of the columns say where each value
goes, and a name with dots makes nested objects:

```sql
SELECT c.id, c.name, c.active, a.city AS "address.city"
FROM customers c LEFT JOIN addresses a ON a.customer_id = c.id
```

```json
{ "id": 7, "name": "Ana", "active": true, "address": { "city": "Curitiba" } }
```

On MySQL quote the alias with backticks. Each value is read as the type of its property:

| The model asks for | What is accepted besides that type |
| --- | --- |
| `integer`, `number` | Text with a number |
| `boolean` | `1`, `0`, and the text `true`, `false`, `t`, `f` |
| `string` | A number |
| `string` with format `date` or `date-time` | The ways databases write them. A time without a zone is UTC |
| `object`, `array` | JSON text, such as the result of `JSON_ARRAYAGG` |
| `null` besides a type that is not text | Empty text |

When a `LEFT JOIN` finds nothing, all columns of the nested object are null. It becomes `null` if the
model allows that, or is left out if the model does not require it.

The row is then validated. A value that does not fit fails the node, and the error names the row and
the field: `row 3 does not fit the data model customer: address.number: cannot read "x" as integer`.
Columns the model does not know stay in the object, unless the model has
`"additionalProperties": false`.

## Keep the objects in a table

The nodes `sql/create-table` and `sql/save-rows` do the opposite: they make a table from a model and
save objects to it. See [Data tables](DATA-TABLES.md).

## Check data anywhere in a workflow

[`fuse/pkg/data/validate`](packages/data.md#validate) checks a list or one value against a model, for
example what a webhook received. [`fuse/pkg/data/model`](packages/data.md#model) returns the schema
of a model, for example for the `jsonSchema` input of `ai/extract`.
