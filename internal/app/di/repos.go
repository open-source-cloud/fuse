package di

import (
	"database/sql"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
	"go.uber.org/fx"
)

// RepoModule provides all repository interfaces, selecting implementations
// based on the DB_DRIVER config (memory, postgres or mysql).
var RepoModule = fx.Module(
	"repo",
	fx.Provide(
		provideBatchWriter,
		provideGraphRepository,
		provideWorkflowRepository,
		providePackageRepository,
		provideJournalRepository,
		provideAwakeableRepository,
		provideClaimRepository,
		provideTraceRepository,
		provideEnvironmentRepository,
		provideCredentialRepository,
		provideSignalRepository,
		provideWorkerTaskRepository,
		provideAPIKeyRepository,
		provideApprovalRepository,
		provideSpendRepository,
		provideAgentRepository,
		provideDataModelRepository,
		provideDataModelRegistry,
		provideDataTableRepository,
		provideFailureRepository,
		provideRunEndRepository,
		provideTestSetRepository,
		provideRetentionRepository,
		provideScheduleRepository,
		provideSlotRepository,
		provideDebounceRepository,
		provideOrphanRepository,
		provideReplayRepository,
	),
)

type repoParams struct {
	fx.In
	Config *config.Config
	Pool   *pgxpool.Pool `optional:"true"`
	MySQL  *sql.DB       `optional:"true"`
	Store  objectstore.ObjectStore
	Writer *repositories.BatchWriter
}

func (p repoParams) usePostgres() bool {
	return p.Config.Database.Driver == config.DBDriverPostgres && p.Pool != nil
}

func (p repoParams) useMySQL() bool {
	return p.Config.Database.Driver == config.DBDriverMySQL && p.MySQL != nil
}

func (p repoParams) storeOptions() []repositories.StoreOption {
	return []repositories.StoreOption{
		repositories.WithRowPayloads(p.Config.Database.RowPayloadLimit),
		repositories.WithBatchWriter(p.Writer),
	}
}

type batchWriterParams struct {
	fx.In
	Config *config.Config
	Pool   *pgxpool.Pool `optional:"true"`
	MySQL  *sql.DB       `optional:"true"`
}

// provideBatchWriter returns the writer that the repositories share, or nil when each write is a commit
// of its own.
func provideBatchWriter(p batchWriterParams) *repositories.BatchWriter {
	db := p.Config.Database
	switch {
	case db.WriteLanes <= 0:
		return nil
	case db.Driver == config.DBDriverPostgres && p.Pool != nil:
		return postgres.NewBatchWriter(p.Pool, db.WriteLanes)
	case db.Driver == config.DBDriverMySQL && p.MySQL != nil:
		return mysql.NewBatchWriter(p.MySQL, db.WriteLanes)
	}
	return nil
}

func provideGraphRepository(p repoParams) repositories.GraphRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres graph repository")
		return postgres.NewGraphRepository(p.Pool, p.Store)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql graph repository")
		return mysql.NewGraphRepository(p.MySQL, p.Store)
	}
	log.Debug().Msg("using memory graph repository")
	return repositories.NewMemoryGraphRepository()
}

func provideWorkflowRepository(p repoParams) repositories.WorkflowRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres workflow repository")
		return postgres.NewWorkflowRepository(p.Pool, p.Store, p.storeOptions()...)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql workflow repository")
		return mysql.NewWorkflowRepository(p.MySQL, p.Store, p.storeOptions()...)
	}
	log.Debug().Msg("using memory workflow repository")
	return repositories.NewMemoryWorkflowRepository()
}

func provideJournalRepository(p repoParams) repositories.JournalRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres journal repository")
		return postgres.NewJournalRepository(p.Pool, p.Store, p.storeOptions()...)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql journal repository")
		return mysql.NewJournalRepository(p.MySQL, p.Store, p.storeOptions()...)
	}
	log.Debug().Msg("using memory journal repository")
	return repositories.NewMemoryJournalRepository()
}

func providePackageRepository(p repoParams) repositories.PackageRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres package repository")
		return postgres.NewPackageRepository(p.Pool, p.Store)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql package repository")
		return mysql.NewPackageRepository(p.MySQL, p.Store)
	}
	log.Debug().Msg("using memory package repository")
	return repositories.NewMemoryPackageRepository()
}

func provideAwakeableRepository(p repoParams) repositories.AwakeableRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres awakeable repository")
		return postgres.NewAwakeableRepository(p.Pool, p.Store)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql awakeable repository")
		return mysql.NewAwakeableRepository(p.MySQL, p.Store)
	}
	log.Debug().Msg("using memory awakeable repository")
	return repositories.NewMemoryAwakeableRepository()
}

func provideClaimRepository(p repoParams) repositories.ClaimRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres claim repository")
		return postgres.NewClaimRepository(p.Pool, p.Config.HA.LeaseTimeout)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql claim repository")
		return mysql.NewClaimRepository(p.MySQL, p.Config.HA.LeaseTimeout)
	}
	log.Debug().Msg("using memory claim repository (no-op)")
	return repositories.NewMemoryClaimRepository()
}

func provideEnvironmentRepository(p repoParams) repositories.EnvironmentRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres environment repository")
		return postgres.NewEnvironmentRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql environment repository")
		return mysql.NewEnvironmentRepository(p.MySQL)
	}
	log.Debug().Msg("using memory environment repository")
	return repositories.NewMemoryEnvironmentRepository()
}

func provideCredentialRepository(p repoParams) repositories.CredentialRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres credential repository")
		return postgres.NewCredentialRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql credential repository")
		return mysql.NewCredentialRepository(p.MySQL)
	}
	log.Debug().Msg("using memory credential repository")
	return repositories.NewMemoryCredentialRepository()
}

func provideTraceRepository(p repoParams) repositories.TraceRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres trace repository")
		return postgres.NewTraceRepository(p.Pool, p.Store, p.storeOptions()...)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql trace repository")
		return mysql.NewTraceRepository(p.MySQL, p.Store, p.storeOptions()...)
	}
	log.Debug().Msg("using memory trace repository")
	return repositories.NewMemoryTraceRepository()
}

// provideSignalRepository returns the durable signal store for postgres and mysql, and nil
// for the memory driver, where signals go straight to the local workflow actor (#103).
func provideSignalRepository(p repoParams) repositories.SignalRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres signal repository")
		return postgres.NewSignalRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql signal repository")
		return mysql.NewSignalRepository(p.MySQL)
	}
	return nil
}

func provideAPIKeyRepository(p repoParams) repositories.APIKeyRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres api key repository")
		return postgres.NewAPIKeyRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql api key repository")
		return mysql.NewAPIKeyRepository(p.MySQL)
	}
	log.Debug().Msg("using memory api key repository")
	return repositories.NewMemoryAPIKeyRepository()
}

func provideApprovalRepository(p repoParams) repositories.ApprovalRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres approval repository")
		return postgres.NewApprovalRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql approval repository")
		return mysql.NewApprovalRepository(p.MySQL)
	}
	log.Debug().Msg("using memory approval repository")
	return repositories.NewMemoryApprovalRepository()
}

func provideSpendRepository(p repoParams, workflows repositories.WorkflowRepository) repositories.SpendRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres spend repository")
		return postgres.NewSpendRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql spend repository")
		return mysql.NewSpendRepository(p.MySQL)
	}
	log.Debug().Msg("using memory spend repository")
	return repositories.NewMemorySpendRepository().WithMetadataOf(workflows)
}

func provideTestSetRepository(p repoParams) repositories.TestSetRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres test set repository")
		return postgres.NewTestSetRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql test set repository")
		return mysql.NewTestSetRepository(p.MySQL)
	}
	log.Debug().Msg("using memory test set repository")
	return repositories.NewMemoryTestSetRepository()
}

func provideAgentRepository(p repoParams) repositories.AgentRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres agent repository")
		return postgres.NewAgentRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql agent repository")
		return mysql.NewAgentRepository(p.MySQL)
	}
	log.Debug().Msg("using memory agent repository")
	return repositories.NewMemoryAgentRepository()
}

func provideDataModelRepository(p repoParams) repositories.DataModelRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres data model repository")
		return postgres.NewDataModelRepository(p.Pool, p.Store)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql data model repository")
		return mysql.NewDataModelRepository(p.MySQL, p.Store)
	}
	log.Debug().Msg("using memory data model repository")
	return repositories.NewMemoryDataModelRepository()
}

func provideDataTableRepository(p repoParams) repositories.DataTableRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres data table repository")
		return postgres.NewDataTableRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql data table repository")
		return mysql.NewDataTableRepository(p.MySQL)
	}
	log.Debug().Msg("using memory data table repository")
	return repositories.NewMemoryDataTableRepository()
}

func provideDataModelRegistry(repo repositories.DataModelRepository) *datamodel.Registry {
	return datamodel.NewRegistry(repo)
}

func provideFailureRepository(p repoParams) repositories.FailureRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres failure repository")
		return postgres.NewFailureRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql failure repository")
		return mysql.NewFailureRepository(p.MySQL)
	}
	log.Debug().Msg("using memory failure repository")
	return repositories.NewMemoryFailureRepository()
}

// provideRetentionRepository returns nil for the memory driver, which keeps executions only until
// the process ends.
func provideRetentionRepository(p repoParams) repositories.RetentionRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres retention repository")
		return postgres.NewRetentionRepository(p.Pool, p.Store)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql retention repository")
		return mysql.NewRetentionRepository(p.MySQL, p.Store)
	}
	return nil
}

func provideScheduleRepository(p repoParams, workflows repositories.WorkflowRepository) repositories.ScheduleRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres schedule repository")
		return postgres.NewScheduleRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql schedule repository")
		return mysql.NewScheduleRepository(p.MySQL)
	}
	log.Debug().Msg("using memory schedule repository")
	return repositories.NewMemoryScheduleRepository(workflows)
}

func provideSlotRepository(p repoParams) repositories.SlotRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres slot repository")
		return postgres.NewSlotRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql slot repository")
		return mysql.NewSlotRepository(p.MySQL)
	}
	log.Debug().Msg("using memory slot repository")
	return repositories.NewMemorySlotRepository()
}

func provideDebounceRepository(p repoParams) repositories.DebounceRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres debounce repository")
		return postgres.NewDebounceRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql debounce repository")
		return mysql.NewDebounceRepository(p.MySQL)
	}
	log.Debug().Msg("using memory debounce repository")
	return repositories.NewMemoryDebounceRepository()
}

func provideWorkerTaskRepository(p repoParams, workflows repositories.WorkflowRepository) repositories.WorkerTaskRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres worker task repository")
		return postgres.NewWorkerTaskRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql worker task repository")
		return mysql.NewWorkerTaskRepository(p.MySQL)
	}
	log.Debug().Msg("using memory worker task repository")
	return repositories.NewMemoryWorkerTaskRepository(func(id workflow.ID) bool {
		wf, err := workflows.Get(id.String())
		return err != nil || wf.State().IsTerminal()
	})
}

// provideOrphanRepository returns nil for the memory driver, which knows no execution of an earlier
// process.
func provideOrphanRepository(p repoParams) repositories.OrphanRepository {
	if p.usePostgres() {
		return postgres.NewOrphanRepository(p.Pool)
	}
	if p.useMySQL() {
		return mysql.NewOrphanRepository(p.MySQL)
	}
	return nil
}

func provideReplayRepository(
	p repoParams, workflows repositories.WorkflowRepository, journals repositories.JournalRepository,
) repositories.ReplayRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres replay repository")
		return postgres.NewReplayRepository(p.Pool, p.Store, p.storeOptions()...)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql replay repository")
		return mysql.NewReplayRepository(p.MySQL, p.Store, p.storeOptions()...)
	}
	log.Debug().Msg("using memory replay repository")
	return repositories.NewMemoryReplayRepository(workflows, journals)
}

func provideRunEndRepository(p repoParams) repositories.RunEndRepository {
	if p.usePostgres() {
		log.Debug().Msg("using postgres run end repository")
		return postgres.NewRunEndRepository(p.Pool)
	}
	if p.useMySQL() {
		log.Debug().Msg("using mysql run end repository")
		return mysql.NewRunEndRepository(p.MySQL)
	}
	log.Debug().Msg("using memory run end repository")
	return repositories.NewMemoryRunEndRepository()
}
