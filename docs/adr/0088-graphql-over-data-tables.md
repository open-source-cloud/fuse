# 0088. Read data tables with GraphQL

- Status: Accepted
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

Data tables answer a JSON filter over HTTP ([ADR-0087](0087-query-data-tables.md)). A page that shows
rows of several tables needs a request for each, and a client has no types to check its queries
against. GraphQL gives both, and many tools speak it. The types come from data models, which people
change while the engine runs. How do we offer it without a second way to filter?

## Decision Drivers

- One filter language, with one implementation.
- Types that follow the data models without a deploy.
- A query must not be able to stop the engine or read more than it says.

## Considered Options

- **`graphql-go/graphql`**, which builds a schema from values at run time
- **`gqlgen`**, which generates Go code from a schema file
- **`graph-gophers/graphql-go`**, which binds a schema text to Go methods
- **A GraphQL server beside the engine**, such as Hasura

## Decision Outcome

`graphql-go/graphql`, with a schema made from the data tables and kept until one of them or a data
model changes. `POST /v1/graphql`, also over `QUERY`, turns each field into the query of ADR-0087.

- It only reads. Rows are written by workflows, which check them against the model.
- The arguments are those of the JSON filter. `select` and `total` come from the fields asked for.
- A null inside a filter is refused. The library leaves it out of the arguments, so
  `{code: {eq: $code}}` with a null `$code` would return every row.
- Requests are limited before the library sees them: length, nesting, fields after fragments are put
  in place, tables, and types inside types. A fragment that contains itself is refused there too,
  because it overflows the stack in the library's validation, which ends the process.
- Database errors are in the log only, with a code in the answer.

### Consequences

- Good: a new data table can be queried at once, with types and descriptions from its model.
- Good: a filter means the same in REST, GraphQL, workflows and agents.
- Bad: the last release of the library is from 2023. It is used behind one package,
  `internal/tablegraph`, so it can be replaced without changing the API.
- Bad: no relations between tables. A request reads each one on its own.
- Neutral: whole numbers are a `Long`, since the `Int` of GraphQL has 32 bits.

## Pros and Cons of the Options

### gqlgen

- Good: active, fast and typed.
- Bad: the schema is fixed when the engine is built.

### graph-gophers/graphql-go

- Good: small, with limits for depth built in.
- Bad: every type needs a Go type with methods, which do not exist for models made at run time.

### A GraphQL server beside the engine

- Good: relations and sums.
- Bad: one more service to run and secure, with access rules and types of its own.

## More Information

- [Data tables](../DATA-TABLES.md#graphql)
- `internal/tablegraph`, `internal/services/graphql_service.go`
