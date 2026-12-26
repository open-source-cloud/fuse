// Package actornames defines the constants and helper functions for Actor names
package actornames

// WorkflowSupervisorName WorkflowSupervisor supervisor actor name
const WorkflowSupervisorName = "workflow_sup"

// MuxServerName is the name of the MuxServer actor
const MuxServerName = "mux_server"

// MuxServerSupName is the name of the MuxServerSup actor
const MuxServerSupName = "mux_server_sup"

// WorkflowInstanceSupervisor is the name of the WorkflowInstanceSup actor
const WorkflowInstanceSupervisor = "workflow_instance_sup"

// PeerNoticesName is the actor that carries notices between nodes. Peers address it by this name.
const PeerNoticesName = "peer_notices"

// FuseApplicationName is the ergo application name (see app.Fuse.Load). Used for etcd ResolveApplication peers.
const FuseApplicationName = "fuse_app"

// WorkflowClaimActorName is the HA workflow claim actor name.
const WorkflowClaimActorName = "workflow_claim"

// PgListenerActorName is the PG LISTEN/NOTIFY actor name.
const PgListenerActorName = "pg_listener"

// CronSchedulerName is the cron scheduler actor name.
const CronSchedulerName = "cron_scheduler"

// IdempotencyCleanerName is the actor that deletes expired idempotency keys.
const IdempotencyCleanerName = "idempotency_cleaner"

// EventTriggerName is the event trigger actor name.
const EventTriggerName = "event_trigger"

// EmailReceiverName is the inbound SMTP receiver actor name.
const EmailReceiverName = "email_receiver"

// SignalDispatcherActorName is the actor that delivers stored workflow signals.
const SignalDispatcherActorName = "signal_dispatcher"

// PackageSyncName is the actor that registers the packages other replicas saved.
const PackageSyncName = "package_sync"

// ExecutionCleanerName is the actor that deletes ended executions after their retention period.
const ExecutionCleanerName = "execution_cleaner"

// OrphanCleanerName is the actor that deletes stored payloads no execution points at.
const OrphanCleanerName = "orphan_cleaner"

// ReplayRunnerName is the actor that starts the replays of batches.
const ReplayRunnerName = "replay_runner"

// QueueTriggerName is the queue trigger actor name.
const QueueTriggerName = "queue_trigger"

// OpenRunWatchName is the actor that finds the open workflows of this node that nothing runs.
const OpenRunWatchName = "open_run_watch"

// WorkerTaskWatchName is the actor that fails the steps no worker finishes.
const WorkerTaskWatchName = "worker_task_watch"

// ConcurrencyQueueName is the actor that starts workflows waiting for a concurrency slot.
const ConcurrencyQueueName = "concurrency_queue"
