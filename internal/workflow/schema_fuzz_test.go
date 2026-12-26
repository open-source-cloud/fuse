package workflow_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// Whatever somebody sends as a workflow, the check answers with problems and never stops the engine.
// One without errors can be built and started.
func FuzzCheckSchema_anyText_isAnsweredWithProblems(f *testing.F) {
	examples, err := filepath.Glob("../../examples/workflows/*.json")
	require.NoError(f, err)
	require.NotEmpty(f, examples)
	for _, file := range examples {
		raw, err := os.ReadFile(file) //nolint:gosec // files of the repository
		require.NoError(f, err)
		f.Add(raw)
	}
	lookups := workflow.SchemaLookups{
		Function:     func(string) (*packages.FunctionMetadata, error) { return &packages.FunctionMetadata{}, nil },
		SchemaExists: func(string) (bool, error) { return true, nil },
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		problems, err := workflow.CheckSchema("", raw, lookups)
		if err != nil || workflow.HasSchemaErrors(problems) {
			return
		}
		schema, err := workflow.NewGraphSchemaFromJSON(raw)
		require.NoError(t, err, "the check found no error")
		graph, err := workflow.NewGraph(schema)
		require.NoError(t, err, "the check found no error")
		workflow.New(pkgwf.NewID(), graph, "").Trigger()
	})
}
