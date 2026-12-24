# Data tables

A [data model](DATA-MODELS.md) can become a table in your own database, and rows that fit the model
can be saved to it by key. With these nodes one workflow downloads a file, reads it, checks each row,
creates the table and saves the rows, and can run again without repeating any. See
[ADR-0086](adr/0086-tables-from-data-models.md) for the reasons behind the design.

Tables live in the database of the credential you give, on MySQL or PostgreSQL, never in the engine's
own. The database user needs rights to create tables for `create-table`, and only to read and write
rows for `save-rows`. Set `readOnly` in the credential to refuse both.

| Function | What it does |
| --- | --- |
| `fuse/pkg/sql/create-table` | Makes the table of a data model, or says what an existing one lacks |
| `fuse/pkg/sql/save-rows` | Inserts rows whose key is new and updates the others |

Both take `driver`, `dsn`, `timeout` and `readOnly` as [the other SQL nodes](packages/sql.md#inputs), and:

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

To look a code up, use `sql/query` in another workflow:

```sql
SELECT code, description, rate, validFrom FROM tariff_codes
WHERE code = ? AND validFrom <= ? ORDER BY validFrom DESC LIMIT 1
```
