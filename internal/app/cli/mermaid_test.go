package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMermaid_PrintsTheFlowchartAndEnds(t *testing.T) {
	cmd, out := newMermaidCommand(), &bytes.Buffer{}
	cmd.SetOut(out)
	cmd.SetArgs([]string{"-c", "../../../examples/workflows/small-test.json"})

	require.NoError(t, cmd.Execute())

	assert.Contains(t, out.String(), "flowchart TB")
	assert.Contains(t, out.String(), "fuse/pkg/logic/sum")
}

func TestMermaid_FailsWithoutAFile(t *testing.T) {
	for _, args := range [][]string{{}, {"-c", "missing.json"}} {
		cmd := newMermaidCommand()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(args)

		assert.Error(t, cmd.Execute(), "%v", args)
	}
}
