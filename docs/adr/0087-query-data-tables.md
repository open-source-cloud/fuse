# 0087. Query data tables with POST and the HTTP QUERY method

- Status: Accepted
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

A workflow can keep rows in a table made from a data model
([ADR-0086](0086-tables-from-data-models.md)). To read them, someone writes SQL in a workflow or
connects to the database. Other systems need to look rows up over HTTP, with filters that have many
conditions, and so do people and agents. How should they ask?

## Decision Drivers

- Filters with nested groups and long lists, which do not fit in a URL.
- Callers never send SQL or a connection string.
- The same answer on MySQL and PostgreSQL.
- Fast on the last page of a large table as on the first.

## Considered Options

- **A JSON filter in the body**, over `POST` and `QUERY`
- **Filters in the query string** of a `GET`
- **An expression language**, such as the one of edge conditions
- **SQL in the request**

## Decision Outcome

A JSON filter, `POST /v1/data-tables/{table}/query`, also answered over `QUERY`
([RFC 10008](https://www.rfc-editor.org/rfc/rfc10008.html)). `QUERY` is a read with a body that
clients may repeat, but some proxies and libraries do not know it yet, so both are supported alike.

- A data table has to be saved before it can be queried. It names the data model, the table, its key
  and a stored credential. That keeps connection strings out of requests, and a table nobody
  saved cannot be read.
- Fields come from the data model. Names are looked up there, and values are read as the type of the
  field and always bound.
- A condition is true or false for a null too, so `not` returns every other row. In SQL it would
  leave the nulls out.
- Pages use a cursor with the values of the last row, not an offset. The key is always the last sort
  field, so no row is skipped or repeated, and nulls are last on both databases.
- One query has limits: 500 conditions, 5,000 values, 1,000 rows and 30 seconds.
- A query needs a key with the `read` scope, although it is a `POST`.
- The same code is behind the `sql/find-rows` node and the `query_data_table` MCP tool.

### Consequences

- Good: one way to filter in the API, workflows and agents.
- Good: a deep page costs the same as the first when the sort follows an index.
- Bad: there is no jump to page 50.
- Bad: no joins, groups or sums. Those stay in `sql/query`.
- Neutral: without an index, a filter reads the whole table, as in any database.
- Neutral: upper case and accents follow the database, except in `containsIgnoreCase` for case.

## Pros and Cons of the Options

### Filters in the query string

- Good: works everywhere and can be cached.
- Bad: long lists pass the limits of proxies, nested groups are hard to write, and values end up in
  access logs.

### An expression language

- Good: compact, and already known from edge conditions.
- Bad: it runs in memory, and turning it into SQL would cover only part of it.

### SQL in the request

- Good: no limits on what can be asked.
- Bad: a caller could read everything the database user can.

## More Information

- [Data tables](../DATA-TABLES.md#query-rows)
- `internal/packages/functions/sql/filter.go`, `internal/packages/functions/sql/find.go`
