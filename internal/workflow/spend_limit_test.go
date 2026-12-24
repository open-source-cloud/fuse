package workflow_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/workflow"
)

func schemaWithLimit(t *testing.T, limit string) *workflow.GraphSchema {
	t.Helper()
	schema, err := workflow.NewGraphSchemaFromJSON([]byte(`{"id":"a","name":"a","nodes":[{"id":"n","function":"fuse/pkg/debug/nil"}],"edges":[],"spendLimit":` + limit + `}`))
	require.NoError(t, err)
	return schema
}

func TestSpendLimitValidation(t *testing.T) {
	tests := map[string]bool{
		`null`:                         true,
		`{}`:                           true,
		`{"runUsd":0.01,"monthUsd":5}`: true,
		`{"runUsd":0}`:                 false,
		`{"dayUsd":-1}`:                false,
	}
	for limit, valid := range tests {
		t.Run(limit, func(t *testing.T) {
			assert.Equal(t, valid, schemaWithLimit(t, limit).Validate() == nil)
		})
	}
}

func TestCloneKeepsSpendLimit(t *testing.T) {
	schema := schemaWithLimit(t, `{"runUsd":0.5}`)

	clone := schema.Clone()

	require.NotNil(t, clone.SpendLimit)
	assert.Equal(t, schema.SpendLimit, clone.SpendLimit)
	assert.NotSame(t, schema.SpendLimit, clone.SpendLimit)
}
