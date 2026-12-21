package workflow

import (
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// sqlPackagePrefix is the function id prefix of the sql package (fuse/pkg/sql).
const sqlPackagePrefix = "fuse/pkg/sql/"

// agentFunctionID is the ai/agent function, whose tool config names credentials.
const agentFunctionID = "fuse/pkg/ai/agent"

// agentSchemaOnlyInputs pick which credentials and servers an agent uses, so they must be written
// in the schema: from flow data a caller could point the agent at any credential.
var agentSchemaOnlyInputs = map[string]struct{}{"toolBindings": {}, "mcpServers": {}}

// ErrAgentToolConfigNotStatic is returned when an agent's toolBindings or mcpServers is not
// written in the schema.
var ErrAgentToolConfigNotStatic = errors.New("toolBindings and mcpServers of an ai/agent node must be written in the schema (source schema), because they choose credentials")

// ErrSQLTextNotStatic is returned when a schema builds the SQL text of a sql node from data
// that is not written in the schema. Values must go in args, bound as parameters.
var ErrSQLTextNotStatic = errors.New("the sql input of a fuse/pkg/sql node must be written in the schema; pass values in args, which are bound as parameters")

// CheckStaticInputs refuses mappings that let run-time data reach inputs that must be fixed by
// the schema author:
//   - the sql input of a sql node must be a literal schema string: flow data, secrets,
//     credentials and {{...}} references would be pasted into the statement (SQL injection);
//   - toolBindings and mcpServers of an ai/agent node must come from the schema, since they
//     choose which credentials the engine resolves.
func (f *GraphSchema) CheckStaticInputs() error {
	functions := make(map[string]string, len(f.Nodes))
	for _, n := range f.Nodes {
		if n != nil {
			functions[n.ID] = n.Function
		}
	}
	for _, e := range f.Edges {
		if e == nil {
			continue
		}
		fn := functions[e.To]
		for _, m := range e.Input {
			if err := checkStaticMapping(fn, m); err != nil {
				return fmt.Errorf("%w (edge %s, node %s)", err, e.ID, e.To)
			}
		}
	}
	return nil
}

func checkStaticMapping(function string, m InputMapping) error {
	switch {
	case strings.HasPrefix(function, sqlPackagePrefix) && m.MapTo == "sql":
		text, isString := m.Value.(string)
		if m.Source != SourceSchema || !isString || secrets.HasSecretRef(text) || secrets.HasCredentialRef(text) {
			return ErrSQLTextNotStatic
		}
	case function == agentFunctionID:
		if _, ok := agentSchemaOnlyInputs[m.MapTo]; ok && m.Source != SourceSchema {
			return ErrAgentToolConfigNotStatic
		}
	}
	return nil
}
