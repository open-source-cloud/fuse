package packages

import (
	"slices"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/a2a"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/approval"
	"github.com/open-source-cloud/fuse/internal/packages/functions/archive"
	"github.com/open-source-cloud/fuse/internal/packages/functions/aws"
	"github.com/open-source-cloud/fuse/internal/packages/functions/azure"
	"github.com/open-source-cloud/fuse/internal/packages/functions/brasilapi"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloudflare"
	cfbrowser "github.com/open-source-cloud/fuse/internal/packages/functions/cloudflare/browser"
	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/open-source-cloud/fuse/internal/packages/functions/debug"
	"github.com/open-source-cloud/fuse/internal/packages/functions/document"
	"github.com/open-source-cloud/fuse/internal/packages/functions/elevenlabs"
	"github.com/open-source-cloud/fuse/internal/packages/functions/email"
	"github.com/open-source-cloud/fuse/internal/packages/functions/fiscal"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gcp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gdrive"
	"github.com/open-source-cloud/fuse/internal/packages/functions/higgsfield"
	"github.com/open-source-cloud/fuse/internal/packages/functions/http"
	"github.com/open-source-cloud/fuse/internal/packages/functions/logic"
	"github.com/open-source-cloud/fuse/internal/packages/functions/mcp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ocr"
	pdfpkg "github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	"github.com/open-source-cloud/fuse/internal/packages/functions/resend"
	"github.com/open-source-cloud/fuse/internal/packages/functions/sftp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/sheet"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ssh"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/packages/functions/telegram"
	"github.com/open-source-cloud/fuse/internal/packages/functions/whatsapp"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type (
	// InternalPackages defines the interface for an internal package
	InternalPackages interface {
		List() []*workflow.Package
	}
)

// NewInternal creates new InternalPackages service. The LLM provider registry is
// injected so the ai package can expose chat/agent functions, the package registry
// backs the agent's tool catalog (synchronous functions become tools), and the metrics
// recorder surfaces LLM token usage to observability (ADR-0029). File functions only
// accept inline content; use NewInternalWithObjectStore to give them the object store.
func NewInternal(providers llm.Registry, registry Registry, fuseMetrics *metrics.FuseMetrics) InternalPackages {
	return NewInternalWithObjectStore(providers, registry, fuseMetrics, nil)
}

// NewInternalWithObjectStore is NewInternal with the object store that file functions (sheet,
// e-mail attachments, ...) read and write user files in (ADR-0019). objects may be nil.
func NewInternalWithObjectStore(
	providers llm.Registry,
	registry Registry,
	fuseMetrics *metrics.FuseMetrics,
	objects objectstore.ObjectStore,
) InternalPackages {
	return NewInternalWithOptions(providers, registry, fuseMetrics, InternalOptions{ObjectStore: objects})
}

// InternalOptions are the engine services some internal packages use. Every field may be nil.
type InternalOptions struct {
	// ObjectStore holds user files (ADR-0019)
	ObjectStore objectstore.ObjectStore
	// MaxFileSize caps the files functions read, in bytes. 0 means files.DefaultMaxSize.
	MaxFileSize int64
	// MaxStreamSize caps the files functions read or write in parts, in bytes. 0 means
	// files.DefaultMaxStreamSize.
	MaxStreamSize int64
	// Cloud configures the aws, gcp, azure and cloudflare packages
	Cloud cloud.Options
	// SSH configures the sftp and ssh packages (ADR-0043, ADR-0044)
	SSH ssh.Options
	// Credentials lets a package save a credential, e.g. after an OAuth connection (ADR-0031)
	Credentials whatsapp.CredentialSaver
	// Secrets resolves credentials an ai/agent node names for its tools (ADR-0031)
	Secrets secrets.SecretStore
	// PDF holds the limits for reading PDFs (ADR-0045)
	PDF pdf.Options
	// OCR configures the ocr package. Its Files and Engine are filled in here.
	OCR ocr.Options
	// Media configures the media package (ADR-0108). Its Files are filled in here.
	Media media.Options
	// Approvals stores the requests of the approval package (ADR-0046)
	Approvals approval.Store
	// Agents keeps ai/agent runs so they survive a restart (ADR-0070)
	Agents agents.Store
	// Live shows the answers of conversations while they are written (ADR-0072)
	Live *agents.Live
	// AgentWorkflows keeps the workflows that agents write (ADR-0112)
	AgentWorkflows ai.WorkflowStore
	// DataModels finds the saved data models (ADR-0060)
	DataModels *datamodel.Registry
	// A2A configures the a2a package, which calls agents outside the engine (ADR-0063)
	A2A a2a.Options
	// WorkerTasks keeps the steps that workers take (ADR-0097)
	WorkerTasks transport.WorkerTasks
	// PublicURL is the engine's address on the internet, used in approval links
	PublicURL string
}

// NewInternalWithOptions is NewInternal with the given engine services.
func NewInternalWithOptions(
	providers llm.Registry,
	registry Registry,
	fuseMetrics *metrics.FuseMetrics,
	opts InternalOptions,
) InternalPackages {
	store, engine := files.New(opts.ObjectStore).WithMaxSize(opts.MaxFileSize).WithMaxStreamSize(opts.MaxStreamSize), pdf.New(opts.PDF)
	if r, ok := registry.(FileUser); ok {
		r.UseFiles(store)
	}
	if r, ok := registry.(WorkerTasksUser); ok && opts.WorkerTasks != nil {
		r.UseWorkerTasks(opts.WorkerTasks)
	}
	opts.OCR.Files, opts.OCR.Engine, opts.Media.Files = store, engine, store
	agent := agentOptions(opts)
	agent.Files = store
	return &DefaultInternalPackages{
		providers:   providers,
		tools:       NewAgentToolRegistry(registry),
		usage:       newUsageRecorder(fuseMetrics),
		files:       store,
		pdf:         engine,
		ocr:         opts.OCR,
		media:       opts.Media,
		cloud:       opts.Cloud,
		ssh:         opts.SSH,
		credentials: opts.Credentials,
		agent:       agent,
		approvals:   opts.Approvals,
		dataModels:  opts.DataModels,
		a2a:         opts.A2A,
		publicURL:   opts.PublicURL,
	}
}

// DefaultInternalPackages service for registering internal packages
type DefaultInternalPackages struct {
	providers   llm.Registry
	tools       ai.ToolRegistry
	usage       ai.UsageRecorder
	files       *files.Store
	pdf         *pdf.Engine
	ocr         ocr.Options
	media       media.Options
	cloud       cloud.Options
	ssh         ssh.Options
	credentials whatsapp.CredentialSaver
	agent       ai.Options
	approvals   approval.Store
	dataModels  *datamodel.Registry
	a2a         a2a.Options
	publicURL   string
}

// List returns the list of internal packages
func (p *DefaultInternalPackages) List() []*workflow.Package {
	emailPkg := email.New(email.Options{Files: p.files})
	whatsappPkg := whatsapp.New(whatsapp.Options{Files: p.files, Credentials: p.credentials})
	return slices.Concat([]*workflow.Package{
		debug.New(),
		logic.New(),
		http.New(p.files),
		system.New(),
		ai.New(p.providers, p.tools, p.usage, p.agent),
		mcp.New(),
		sqlpkg.New(p.dataModels, p.files),
		a2a.New(p.a2a),
		brasilapi.New(),
		sheet.New(p.files),
		archive.New(p.files),
		data.New(p.dataModels, p.files),
		data.NewStats(p.files),
		data.NewAnalysis(p.files),
		pdfpkg.New(p.files, p.pdf),
		ocr.New(p.ocr),
		media.New(p.media),
		fiscal.New(p.files, p.providers, p.usage),
		document.New(p.files),
		aws.New(p.files, p.cloud),
		gcp.New(p.files, p.cloud),
		azure.New(p.files, p.cloud),
		sftp.New(p.files, p.ssh.Conn),
		ssh.New(p.files, p.ssh),
		gdrive.New(p.files, gdrive.Options{}),
		higgsfield.New(higgsfield.Options{Files: p.files}),
		cfbrowser.New(p.files, cfbrowser.Options{}),
		elevenlabs.New(elevenlabs.Options{Files: p.files}),
		emailPkg,
		telegram.New(p.files),
		whatsappPkg,
		approval.New(approval.Options{
			Store:                p.approvals,
			PublicURL:            p.publicURL,
			SendEmail:            functionOf(emailPkg, "send"),
			SendWhatsAppText:     functionOf(whatsappPkg, "send-text"),
			SendWhatsAppTemplate: functionOf(whatsappPkg, "send-template"),
		}),
	}, cloudflare.New(p.files, cloudflare.Options{Cloud: p.cloud}),
		resend.New(resend.Options{Files: p.files, Credentials: p.credentials}))
}

// functionOf returns a function of a package, so another package can reuse it.
func functionOf(pkg *workflow.Package, id string) workflow.Function {
	for _, fn := range pkg.Functions {
		if fn.ID == id {
			return fn.Function
		}
	}
	return nil
}
