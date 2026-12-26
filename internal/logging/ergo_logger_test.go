package logging

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
)

func TestErgoSource_NamesTheApplication(t *testing.T) {
	source := gen.MessageLogApplication{Node: "fuse@localhost", Name: "fuse_app"}

	assert.Equal(t, "fuse_app", ergoSource(source, true))
	assert.Contains(t, ergoSource(source, false), "fuse_app")
}
