package services

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// openRunsPage is how many open executions are read at a time.
const openRunsPage = 500

type (
	// PackageInUseError refuses to delete a package that workflows need.
	PackageInUseError struct {
		PackageID string
		// UsedBy are the ids of the workflows, in order.
		UsedBy []string
	}

	// PackageRemover deletes packages that nothing needs.
	PackageRemover interface {
		// Delete removes a package. It returns a PackageInUseError when a saved workflow has a step of
		// it, or when a workflow with open executions has one in any of its versions: such an execution
		// could not go on.
		Delete(packageID string) error
	}

	packageRemover struct {
		packages  repositories.PackageRepository
		registry  packages.Registry
		graphs    repositories.GraphRepository
		workflows repositories.WorkflowRepository
	}
)

func (e *PackageInUseError) Error() string {
	return fmt.Sprintf("package %s is used by %s", e.PackageID, strings.Join(e.UsedBy, ", "))
}

// NewPackageRemover creates a PackageRemover.
func NewPackageRemover(
	packageRepo repositories.PackageRepository, registry packages.Registry,
	graphs repositories.GraphRepository, workflows repositories.WorkflowRepository,
) PackageRemover {
	return &packageRemover{packages: packageRepo, registry: registry, graphs: graphs, workflows: workflows}
}

func (r *packageRemover) Delete(packageID string) error {
	if packages.IsReservedID(packageID) {
		return fmt.Errorf("%w: %s", packages.ErrReservedPackageID, packageID)
	}
	// The rows are read and not the definition, so that a package whose definition is lost can be
	// deleted too.
	saved, err := r.packages.UpdatedAt()
	if err != nil {
		return err
	}
	if _, ok := saved[packageID]; !ok {
		return repositories.ErrPackageNotFound
	}
	usedBy, err := r.usedBy(packageID)
	if err != nil {
		return err
	}
	if len(usedBy) > 0 {
		return &PackageInUseError{PackageID: packageID, UsedBy: usedBy}
	}
	if err := r.packages.Delete(packageID); err != nil {
		return err
	}
	r.registry.Unregister(packageID)
	return nil
}

func (r *packageRemover) usedBy(packageID string) ([]string, error) {
	items, err := r.graphs.List()
	if err != nil {
		return nil, err
	}
	var usedBy []string
	for _, item := range items {
		graph, err := r.graphs.FindByID(item.SchemaID)
		if errors.Is(err, repositories.ErrGraphNotFound) || errors.Is(err, objectstore.ErrObjectNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read workflow %s: %w", item.SchemaID, err)
		}
		if schema := graph.Schema(); schema.UsesPackage(packageID) {
			usedBy = append(usedBy, item.SchemaID)
		}
	}

	open, err := r.schemasWithOpenRuns()
	if err != nil {
		return nil, err
	}
	for schemaID := range open {
		if slices.Contains(usedBy, schemaID) {
			continue
		}
		versions, err := r.graphs.ListVersions(schemaID)
		if errors.Is(err, repositories.ErrGraphNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the versions of workflow %s: %w", schemaID, err)
		}
		if slices.ContainsFunc(versions, func(v workflow.SchemaVersion) bool { return v.Schema.UsesPackage(packageID) }) {
			usedBy = append(usedBy, schemaID)
		}
	}
	slices.Sort(usedBy)
	return usedBy, nil
}

// schemasWithOpenRuns returns the ids of the workflows with executions that did not end, also of the
// ones deleted since.
func (r *packageRemover) schemasWithOpenRuns() (map[string]struct{}, error) {
	ids := map[string]struct{}{}
	for _, state := range []workflow.State{workflow.StateUntriggered, workflow.StateRunning, workflow.StateSleeping} {
		for page := 1; ; page++ {
			runs, err := r.workflows.FindExecutions(repositories.ExecutionListFilter{Status: state.String(), Page: page, Size: openRunsPage})
			if err != nil {
				return nil, fmt.Errorf("list open executions: %w", err)
			}
			for _, run := range runs.Items {
				ids[run.SchemaID] = struct{}{}
			}
			if page >= runs.LastPage {
				break
			}
		}
	}
	return ids, nil
}
