# 0060. Data models as versioned JSON Schemas

- Status: Accepted
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

Workflows pass objects between nodes with nothing that says what the objects look like. A renamed
column or a text where a number was expected shows up several nodes later, or in the customer's
system. Rows from `sql/query` are flat and carry the types of the driver: MySQL gives `1` for true
and text for a decimal. How should FUSE describe data, and how should SQL rows become that data?

## Decision Drivers

- One description, used by many workflows, that does not change under a workflow that pinned it.
- A format that people, tools and AI models already know.
- A wrong value must be a clear error, not a guess.
- Tables in the engine's database are normalized and have no JSON columns.

## Considered Options

For the description:

- **JSON Schema documents**
- **Our own field list**, like the parameters of package functions

For storage:

- **The document in the object store, with a reference in the database**
- **One table row per schema keyword**
- **A JSON column**

For mapping rows:

- **Column aliases as paths** (`city AS "address.city"`)
- **A separate mapping object** from fields to columns

## Decision Outcome

- Models are JSON Schema documents, checked with `google/jsonschema-go`, which the AI package and the
  MCP SDK already use.
- The document goes to the object store and `data_model_versions` keeps its reference, as workflow
  schemas do ([ADR-0019](0019-object-store-payload-externalization.md)). The database holds what is queried:
  name, version, title, description and date. The latest version is the highest number, with no
  second place that could disagree.
- A version is immutable. Saving an equal schema makes no version, so a deploy script can save the
  same files each time.
- Column aliases are the mapping. The query already names its columns, and the same convention lets
  `from-sql` write the nested schema of a query.
- Rows are converted before validation, only between forms that mean the same (`1` and `true`, `"10"`
  and `10`). Everything else is an error with the row and the field.
- A decimal column becomes text with a pattern. A float would lose digits of large amounts.
- `from-sql` takes the name of a credential or secret, never a connection string, so none ends up in
  a request log.
- A `$ref` may name another model. No schema is read from the network or from files.

### Consequences

- Good: one source of truth for the shape of data, also for AI nodes and for clients of the API.
- Good: a change in a customer's table fails at the query, with a message that says where.
- Bad: models need the object store to be durable, as workflow schemas do.
- Bad: `format` is not checked, because the library does not check it.
- Bad: an unpinned reference reads the database and object store on each run of the node.
- Neutral: deleting a model does not look for workflows that use it.
- Neutral: checking that a named model exists when a workflow is saved can come later.

## Pros and Cons of the Options

### One table row per schema keyword

- Good: every part of a model could be queried with SQL.
- Bad: JSON Schema is recursive and open, so the tables would hold names and values of anything, and
  a document would need many joins to be read back.

### A separate mapping object

- Good: works with a query that cannot be changed.
- Bad: a second list of names to keep equal to the query.

## More Information

- [Data models](../DATA-MODELS.md)
- [ADR-0050](0050-deterministic-data-package.md), the data package that `validate` and `model` joined
- `internal/datamodel`, `internal/packages/functions/sql/describe.go`
