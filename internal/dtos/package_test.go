package dtos_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
)

func TestPackageDTO_KeepsRepeatable(t *testing.T) {
	// Arrange
	pkg := workflow.NewPackage("acme/reports",
		workflow.NewFunction("read", workflow.FunctionMetadata{Transport: transport.HTTP, Repeatable: true}, nil),
		workflow.NewFunction("send", workflow.FunctionMetadata{Transport: transport.HTTP}, nil),
	)

	// Act
	got := dtos.FromPackageDTO(dtos.ToPackageDTO(pkg))

	// Assert
	assert.True(t, got.Functions[0].Metadata.Repeatable)
	assert.False(t, got.Functions[1].Metadata.Repeatable)
}
