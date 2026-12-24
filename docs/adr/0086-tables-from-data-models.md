# 0086. Tables from data models, and rows saved by key

- Status: Accepted
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

A workflow can read a file and check its rows against a data model
([ADR-0060](0060-data-models.md)), but to keep them someone writes the table by hand and the
workflow inserts row by row. For reference data with thousands of rows, loaded again each day, that
is slow and repeats rows. How should FUSE turn a model into a table and keep its rows up to date?

## Decision Drivers

- Running a workflow again must give the same table, since nodes are retried.
- No row is lost or cut without an error.
- Tables are normalized: no JSON columns.
- MySQL and PostgreSQL, with the same behavior.
- Data of a customer is not kept in the engine's own database.

## Considered Options

- **Nodes in the SQL package, on the customer's database**
- **Tables kept by the engine**, in its own database
- **A migration tool or ORM**, such as Atlas or GORM

## Decision Outcome

`sql/create-table` and `sql/save-rows`, which work on the database of a credential.

- The fields of a model are columns, those of nested objects too, and a list is a child table with a
  foreign key. A model that would need a JSON column is refused.
- Every table has a numbered `id`, which the child tables use, and a unique index on the key the
  workflow names.
- `create-table` only adds. By default it fails when the table differs from the model, and with
  `onChange: add` it adds columns and child tables. It never drops or changes a column.
- `save-rows` always needs a key, and a unique index on it. Without one MySQL would insert the same
  rows again without an error.
- All rows are checked before the first is written, and written in one transaction with statements
  of up to 500 rows.
- Names are checked and quoted, and values are always bound.
- An exact number keeps its size in the pattern of the model (`[0-9]{1,8}` before the point and
  `[0-9]{1,2}` after), so a table described with `from-sql` and made again has the same columns.

### Consequences

- Good: a load can be repeated or retried without repeating rows.
- Good: the table is a normal one, which any tool can read.
- Bad: up to 100,000 rows at a time, all in memory. Larger files need to be read in parts.
- Bad: a person has to change a column whose type or size changes in the model.
- Bad: on MySQL, `CREATE` and `ALTER` cannot be undone together.
- Neutral: rows that are gone from the source stay in the table.

## Pros and Cons of the Options

### Tables kept by the engine

- Good: no credential to set up.
- Bad: a large load would compete with running workflows for the engine's database, and customer data
  would be mixed with the engine's.

### A migration tool or ORM

- Good: handles many more kinds of change.
- Bad: a large dependency that wants to own the schema, for a task that only creates and adds.

## More Information

- [Data tables](../DATA-TABLES.md)
- `internal/datamodel/table.go`, `internal/packages/functions/sql/layout.go`
