# 0065. Node discovery is optional and only carries notices

- Status: Accepted
- Date: 2026-12-24
- Deciders: FUSE maintainers

## Context and Problem Statement

Fuse nodes share their work through the database: leases, heartbeats and signals
([ADR-0018](0018-high-availability-and-clustering.md),
[ADR-0035](0035-cross-replica-signal-delivery.md)). They could also connect to each other, with a
static list or etcd, which was used only to copy workflow schemas. That copy never worked: its
message type was not registered for the ergo network, and the etcd subscription failed. With a
shared database it is not needed either.

Container platforms differ. Some give each container an address the others can reach, some do not,
and few come with etcd. How do nodes find each other there, and what is it for?

## Decision Drivers

- Several replicas must work on a platform with no traffic between them.
- No extra service by default.
- Losing a node or the network between nodes must not lose work.

## Considered Options

- **A. The database holds the work, and nodes only tell each other to look at it now** (chosen).
- **B. Send signals and claims from node to node.** Faster, but work depends on the network, and it
  cannot run on platforms without it.
- **C. Require Redis or etcd for more than one replica.** One more service to run everywhere.

## Decision Outcome

Chosen: **A**. `HA_ENABLED=true` with a shared database is enough on any platform. Turning on
`CLUSTER_ENABLED` adds notices: "a signal is stored", "a package was saved". A node that gets one
reads the database at once instead of at its next poll. A notice carries no data, so a lost one
costs up to one poll interval and nothing else.

`CLUSTER_DISCOVERY_MODE` chooses how notices travel:

| Mode | How nodes are found | Connections between nodes | Extra service |
| --- | --- | --- | --- |
| `database` | the address in their HA heartbeat | yes | none |
| `dns` | a name with one A record per node | yes | none |
| `redis` | pub/sub on Valkey or Redis | no | Valkey or Redis |
| `static` (default) | `CLUSTER_PEER_NODES` | yes | none |
| `etcd` | the ergo etcd registrar | yes | etcd |

- In `database` and `dns` mode a node is named after its address (`fuse@10.0.0.7`), so an address is
  all a peer needs. The address comes from `CLUSTER_ADVERTISE_HOST`, then `POD_IP`, then the
  interface of the default route.
- These two modes refuse the default `CLUSTER_COOKIE`, which is public. `static` and `etcd` still
  accept it, so an upgrade does not stop a running cluster.
- The schema copy between nodes is removed.

### Consequences

- Good: the same setup runs on every platform, and discovery can be added or removed at any time.
- Good: a cancel or a result that lands on another node arrives in tens of milliseconds instead of
  up to `SIGNALS_POLL_INTERVAL`.
- Bad: with the memory driver, nodes share nothing, with or without discovery.
- Bad: traffic between nodes is not encrypted. It belongs on a private network.
- Neutral: triggers are not spread over the nodes. The node that takes a request runs the workflow.

## More Information

- Code: `internal/cluster`, `internal/actors/peer_notices.go`, `internal/actors/package_sync.go`.
- What works on each cloud: [docs/DEPLOYMENT.md](../DEPLOYMENT.md#several-replicas-on-container-platforms).
- Changes the cluster part of [ADR-0018](0018-high-availability-and-clustering.md).
