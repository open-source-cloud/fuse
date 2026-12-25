# SQL

Package id: `fuse/pkg/sql`

Runs parameterized SQL on a customer database, for example an ERP that has no usable API.
Postgres uses `pgx` (already an engine dependency) and MySQL or MariaDB uses
`go-sql-driver/mysql`. SQL Server can follow.

## Functions

| Function | What it does |
| --- | --- |
| `fuse/pkg/sql/query` | Runs a read statement and returns rows as objects |
| `fuse/pkg/sql/exec` | Runs a statement that changes data and returns rows affected |
| `fuse/pkg/sql/create-table` | Makes the table of a [data model](../DATA-TABLES.md) |
| `fuse/pkg/sql/save-rows` | Inserts and updates [rows by key](../DATA-TABLES.md#save-rows) |
| `fuse/pkg/sql/load-rows` | Saves [a file of rows by key](../DATA-TABLES.md#load-rows), in batches |
| `fuse/pkg/sql/find-rows` | Reads rows with a [filter](../DATA-TABLES.md#find-rows) instead of SQL |

### Inputs

| Input | Type | Notes |
| --- | --- | --- |
| `driver` | string | `postgres` (default) or `mysql` |
| `dsn` | string | Connection string, mapped from a credential |
| `sql` | string | SQL with placeholders: `$1`, `$2` on Postgres, `?` on MySQL |
| `args` | list | Values bound to the placeholders, in order |
| `timeout` | int | Seconds, default 30, at most 300 |
| `limit` | int | `query` only: maximum rows, default 1000, at most 100000. With `output: file`, any number, default every row |
| `output` | string | `query` only: `values` (default) or `file`. See [large results](#large-results) |
| `file` | string | `query` only, with `output: file`: key to keep the file under |
| `dataModel` | string | `query` only: [data model](../DATA-MODELS.md#map-rows-to-objects) each row becomes, e.g. `customer` or `customer@2` |
| `readOnly` | bool | `exec` only: refuse to run (map it from the credential) |

Values from node input only ever travel as bound parameters. Do not build the `sql` text from
flow data.

For MySQL add `parseTime=true` to the DSN so dates come back as dates.

### Output

`query`: `rows` (objects keyed by column), `columns`, `count` and `truncated`. Text columns come
back as strings and dates as RFC 3339 strings. With `dataModel`, each row is the object the model
describes, and a row that does not fit fails the node.

With `output: file` there is no `rows`. `rowsFile` holds the reference to the file instead.

`exec`: `rowsAffected` and, on MySQL, `lastInsertId`.

### Large results

Rows returned as values are held in memory and stored with the execution. For more than some
thousands of rows, set `output` to `file`: the rows go from the database to a file one by one, and
the node returns a reference to it. [`load-rows`](../DATA-TABLES.md#load-rows) saves such a file to a
table. An agent cannot ask for a file.

```json
{ "rowsFile": { "file": "tmp/<workflowId>/<execId>.jsonl.gz", "format": "jsonl", "dataModel": "customer@2", "count": 1000000 } }
```

The file is gzip JSON Lines, one object per line. Without `file` it is temporary and is deleted with
the execution. With `file` it is kept until you delete it. When the query fails, no file is left.
`FILES_MAX_STREAM_SIZE_MB` (10240) limits its size after compression, and `timeout` still applies to
the whole query. See [ADR-0090](../adr/0090-rows-passed-between-nodes-as-files.md).

## Safety

- `query` only accepts statements that start with `SELECT`, `WITH`, `SHOW`, `EXPLAIN`,
  `DESCRIBE`, `VALUES` or `TABLE`, and runs them in a read-only transaction, so the database
  refuses writes hidden in a query (for example a Postgres CTE with `DELETE`). MySQL
  `SELECT ... INTO OUTFILE` and `INTO DUMPFILE` are refused too, since they write a file on the
  database server. The check fails closed: any statement that contains the word `outfile` or
  `dumpfile` anywhere, even in a string, an identifier or a comment, is refused by `query`.
- A read-only transaction only stops table writes. Functions such as Postgres
  `pg_read_file` and `pg_advisory_lock` or MySQL `LOAD_FILE` still run when the user has the
  privilege, so connect with a least-privilege user: `SELECT` on the tables the workflow needs,
  no superuser, no `pg_read_server_files` role on Postgres and no `FILE` privilege on MySQL.
- To make a whole connection read-only, give the credential a `readOnly` field set to `true` and
  map it into `exec`. Better still, use a database user that only has `SELECT`.
- The `sql` input must be written in the schema (`"source": "schema"`, a plain string). A schema
  that maps it from the flow, a secret, a credential or a `{{...}}` reference is refused on save,
  so run-time data can only reach the database as bound `args`, never as SQL text.
- The engine's own database (`DB_POSTGRES_DSN`, `DB_MYSQL_DSN` or `DATABASE_URL`) is refused,
  whatever user the connection string names: same host and port, a loopback alias of it, an IP
  of its host, or the same Neon endpoint (also when passed in `options`). `0.0.0.0` and `::`
  count as loopback, and a connection string with the engine's own user and password is refused
  on any host. Each connection is checked again when it dials: the engine resolves the host
  itself and refuses an address that is its database's private or loopback address, so a host
  name pointed at the engine's database, now or after a DNS change, is refused too. Public
  addresses are matched by host name only, because managed databases such as Neon put many
  customers behind the same proxy addresses. Workflows can never read or change the engine's
  schemas, runs, credentials or API keys.
- `SQL_ALLOWED_DATABASES` lets workflows use other MySQL databases on the engine's own server, for
  a small installation with one server. See [below](#a-database-on-the-engines-server).
- `exec`, `create-table`, `save-rows`, `load-rows` and `find-rows` are never offered to `ai/agent` as tools. `query` is offered only when the agent node
  binds its `dsn` (see below), so a model never picks or sees the connection string.
- Some connection string options are always turned off, whatever the DSN says: MySQL
  `multiStatements`, `allowAllFiles` and `interpolateParams`, and the Postgres simple protocol.
- `query` and `exec` run exactly one statement. A text with a second one, such as `; COMMIT`, is
  refused by the database, so use one node per statement.
- The `timeout` also reaches the database, as `statement_timeout` on Postgres and
  `max_execution_time` on MySQL, so a query does not go on running after its node gave up. MariaDB
  has no such setting: there only the node stops waiting.

### A database on the engine's server

Set `SQL_ALLOWED_DATABASES` to a comma separated list of database names, for example `crm,reports`.
It works with MySQL only. A connection string is accepted when it uses the same host name as the
engine's, names one of these databases, and logs in with a user that has no access to the engine's
database. Create that user with rights on its own database only:

```sql
CREATE DATABASE crm;
CREATE USER 'crm'@'%' IDENTIFIED BY '...';
GRANT SELECT, INSERT, UPDATE, DELETE ON crm.* TO 'crm'@'%';
```

The engine checks this on every new connection and refuses a user that can see its database or the
`mysql` system database. It does not see roles that are granted but not active by default, so do not
grant any. The engine's own database is refused even when it is in the list. Workflows then share
the server's memory, connections and disk with the engine.

## Agents

An `ai/agent` node can offer `query` as a tool with the connection bound in `toolBindings`
([ADR-0042](../adr/0042-agent-tool-credentials-bound-on-the-node.md)). The model writes only the
SQL; the engine resolves the credential in the workflow's environment and fills in `dsn`.

```json
{
  "source": "schema",
  "mapTo": "toolBindings",
  "value": [
    {
      "function": "fuse/pkg/sql/query",
      "bind": { "driver": "postgres", "dsn": "{{credential:reporting.dsn}}" }
    }
  ]
}
```

- Bound inputs are hidden from the model, and the model cannot override them.
- `toolBindings` (and `mcpServers`) must be written in the schema; a schema that maps them from
  the flow is refused, so a caller cannot pick the credential.
- The connection string and its password are removed from errors and results before they go
  back to the model.
- The model still sees the rows the query returns. Connect with a read-only, least-privilege
  user that can only `SELECT` the tables the agent needs, and keep `limit` low.

## Connections

Each distinct connection string gets a small pool (5 open connections, idle ones closed after
5 minutes), shared by every node that uses it on that replica. A pool that is not used for 15
minutes is closed and removed, and every pool is closed when the server stops.

## Example

```json
{
  "id": "to-orders",
  "from": "trigger",
  "to": "orders",
  "input": [
    { "source": "credential", "variable": "erp.dsn", "mapTo": "dsn" },
    { "source": "schema", "value": "SELECT id, total FROM orders WHERE customer_id = $1", "mapTo": "sql" },
    { "source": "flow", "variable": "trigger.args", "mapTo": "args" }
  ]
}
```

where `orders` is a node with `"function": "fuse/pkg/sql/query"`.

## Running the tests against real databases

```bash
DB_POSTGRES_DSN="postgres://user:pass@localhost:5432/db?sslmode=disable" \
DB_MYSQL_DSN="user:pass@tcp(localhost:3306)/db?parseTime=true" \
go test ./internal/packages/functions/sql/
```
