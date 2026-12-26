// Package actornames defines the constants and helper functions for Actor names.
//
// Names are gen.Atom and not string: ergo refuses a message to a string, and the compiler cannot
// tell, because Send takes any.
package actornames

import "ergo.services/ergo/gen"

// WorkflowSupervisorName WorkflowSupervisor supervisor actor name
const WorkflowSupervisorName gen.Atom = "workflow_sup"

// MuxServerName is the name of the MuxServer actor
const MuxServerName gen.Atom = "mux_server"

// MuxServerSupName is the name of the MuxServerSup actor
const MuxServerSupName gen.Atom = "mux_server_sup"

// WorkflowInstanceSupervisor is the name of the WorkflowInstanceSup actor
const WorkflowInstanceSupervisor gen.Atom = "workflow_instance_sup"

// PeerNoticesName is the actor that carries notices between nodes. Peers address it by this name.
const PeerNoticesName gen.Atom = "peer_notices"

// FuseApplicationName is the ergo application name (see app.Fuse.Load). Used for etcd ResolveApplication peers.
const FuseApplicationName gen.Atom = "fuse_app"

// WorkflowClaimActorName is the HA workflow claim actor name.
const WorkflowClaimActorName gen.Atom = "workflow_claim"

// PgListenerActorName is the PG LISTEN/NOTIFY actor name.
const PgListenerActorName gen.Atom = "pg_listener"

// CronSchedulerName is the cron scheduler actor name.
const CronSchedulerName gen.Atom = "cron_scheduler"

// IdempotencyCleanerName is the actor that deletes expired idempotency keys.
const IdempotencyCleanerName gen.Atom = "idempotency_cleaner"

// EventTriggerName is the event trigger actor name.
const EventTriggerName gen.Atom = "event_trigger"

// EmailReceiverName is the inbound SMTP receiver actor name.
const EmailReceiverName gen.Atom = "email_receiver"

// SignalDispatcherActorName is the actor that delivers stored workflow signals.
const SignalDispatcherActorName gen.Atom = "signal_dispatcher"

// PackageSyncName is the actor that registers the packages other replicas saved.
const PackageSyncName gen.Atom = "package_sync"

// ExecutionCleanerName is the actor that deletes ended executions after their retention period.
const ExecutionCleanerName gen.Atom = "execution_cleaner"

// OrphanCleanerName is the actor that deletes stored payloads no execution points at.
const OrphanCleanerName gen.Atom = "orphan_cleaner"

// ReplayRunnerName is the actor that starts the replays of batches.
const ReplayRunnerName gen.Atom = "replay_runner"

// QueueTriggerName is the queue trigger actor name.
const QueueTriggerName gen.Atom = "queue_trigger"

// OpenRunWatchName is the actor that finds the open workflows of this node that nothing runs.
const OpenRunWatchName gen.Atom = "open_run_watch"

// WorkerTaskWatchName is the actor that fails the steps no worker finishes.
const WorkerTaskWatchName gen.Atom = "worker_task_watch"

// ConcurrencyQueueName is the actor that starts workflows waiting for a concurrency slot.
const ConcurrencyQueueName gen.Atom = "concurrency_queue"
