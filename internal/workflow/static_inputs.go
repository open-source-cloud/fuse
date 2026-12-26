package workflow

import (
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// sqlPackagePrefix is the function id prefix of the sql package (fuse/pkg/sql).
const sqlPackagePrefix = "fuse/pkg/sql/"

// d1QueryFunctionID runs SQL on a Cloudflare D1 database, with its values in params.
const d1QueryFunctionID = "fuse/pkg/cloudflare/d1/query"

// sftpPackagePrefix and sshPackagePrefix are the function id prefixes of the packages that open
// SSH connections.
const (
	sftpPackagePrefix = "fuse/pkg/sftp/"
	sshPackagePrefix  = "fuse/pkg/ssh/"
)

// ErrSSHCommandNotStatic is returned when a schema builds the command of an ssh node from data
// that is not written in the schema. Values must go in args, which are quoted.
var ErrSSHCommandNotStatic = errors.New("the command input of a fuse/pkg/ssh node must be written in the schema; pass values in args, which are quoted")

// sshServerInputs say which server a node connects to, sshCredentialInputs what it signs in with.
var (
	sshServerInputs     = map[string]struct{}{"host": {}, "port": {}, "username": {}, "hostKey": {}}
	sshCredentialInputs = map[string]struct{}{"password": {}, "privateKey": {}, "passphrase": {}}
)

// ErrSSHServerFromFlow is returned when run-time data picks the server of an SSH connection.
var ErrSSHServerFromFlow = errors.New("host, port, username and hostKey of an SSH connection must be written in the schema or come from a credential, because the node's credentials are sent there")

// ErrSSHCredentialNotFromStore is returned when a password or key is not a credential or secret.
var ErrSSHCredentialNotFromStore = errors.New("password, privateKey and passphrase of an SSH connection must come from a credential or a secret")

// agentFunctionID is the ai/agent function, whose tool config names credentials.
const agentFunctionID = "fuse/pkg/ai/agent"

// agentSchemaOnlyInputs pick which credentials, servers and other agents an agent uses, so they must
// be written in the schema: from flow data a caller could point the agent at any of them.
var agentSchemaOnlyInputs = map[string]struct{}{"toolBindings": {}, "mcpServers": {}, "agents": {}, "workflows": {}}

// ErrAgentToolConfigNotStatic is returned when an agent's toolBindings, mcpServers, agents or workflows is not
// written in the schema.
var ErrAgentToolConfigNotStatic = errors.New("toolBindings, mcpServers, agents and workflows of an ai/agent node must be written in the schema (source schema), because they choose what the agent can reach")

// a2aPackagePrefix is the function id prefix of the package that calls outside agents.
const a2aPackagePrefix = "fuse/pkg/a2a/"

// ErrA2AAgentFromFlow is returned when run-time data picks the agent an a2a node calls.
var ErrA2AAgentFromFlow = errors.New("the url input of a fuse/pkg/a2a node must be written in the schema or come from a credential, because the node's token is sent there")

// ErrSQLTextNotStatic is returned when a schema builds the SQL text of a sql node from data
// that is not written in the schema. Values must go in args, bound as parameters.
var ErrSQLTextNotStatic = errors.New("the sql input of a node must be written in the schema; pass values in args (params on Cloudflare D1), which are bound as parameters")

// ErrSQLTableNotStatic is returned when run-time data picks the table of a sql node.
var ErrSQLTableNotStatic = errors.New("the table input of a fuse/pkg/sql node must be written in the schema, so that run-time data cannot pick another table")

// IsStaticInputError reports whether err comes from CheckStaticInputs. It is the author's mistake,
// and its text says how to fix it.
func IsStaticInputError(err error) bool {
	for _, target := range []error{
		ErrSQLTextNotStatic, ErrSQLTableNotStatic, ErrAgentToolConfigNotStatic, ErrSSHServerFromFlow, ErrSSHCredentialNotFromStore,
		ErrSSHCommandNotStatic, ErrA2AAgentFromFlow,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// CheckStaticInputs refuses mappings that let run-time data reach inputs that must be fixed by
// the schema author:
//   - the sql input of a sql or Cloudflare D1 node must be a literal schema string: flow data, secrets,
//     credentials and {{...}} references would be pasted into the statement (SQL injection);
//   - the table input of a sql node must be one too, so a caller cannot pick another table;
//   - the command input of an ssh node must be a literal schema string, for the same reason;
//   - host, port, username and hostKey of an sftp or ssh node must not be flow data, which could send
//     its credentials to another server; and those credentials must come from the secret store;
//   - url of an a2a node must not be flow data, which could send its token to another agent;
//   - toolBindings, mcpServers, agents and workflows of an ai/agent node must come from the schema, since
//     they choose which credentials the engine resolves and which workflows it runs.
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
	case (strings.HasPrefix(function, sqlPackagePrefix) || function == d1QueryFunctionID) && m.MapTo == "sql":
		if !isPlainSchemaText(m) {
			return ErrSQLTextNotStatic
		}
	case strings.HasPrefix(function, sqlPackagePrefix) && m.MapTo == "table":
		if !isPlainSchemaText(m) {
			return ErrSQLTableNotStatic
		}
	case strings.HasPrefix(function, sshPackagePrefix) && m.MapTo == "command":
		if !isPlainSchemaText(m) {
			return ErrSSHCommandNotStatic
		}
	case strings.HasPrefix(function, sftpPackagePrefix), strings.HasPrefix(function, sshPackagePrefix):
		return checkSSHConnectionMapping(m)
	case strings.HasPrefix(function, a2aPackagePrefix):
		if m.MapTo == "url" && m.Source == SourceFlow {
			return ErrA2AAgentFromFlow
		}
	case function == agentFunctionID:
		if _, ok := agentSchemaOnlyInputs[m.MapTo]; ok && m.Source != SourceSchema {
			return ErrAgentToolConfigNotStatic
		}
	}
	return nil
}

// isPlainSchemaText reports whether a mapping is text written in the schema, with no references.
func isPlainSchemaText(m InputMapping) bool {
	text, isString := m.Value.(string)
	return m.Source == SourceSchema && isString && !secrets.HasSecretRef(text) && !secrets.HasCredentialRef(text)
}

// checkSSHConnectionMapping checks the inputs that open an SSH connection (ADR-0043).
func checkSSHConnectionMapping(m InputMapping) error {
	if _, ok := sshServerInputs[m.MapTo]; ok && m.Source == SourceFlow {
		return ErrSSHServerFromFlow
	}
	if _, ok := sshCredentialInputs[m.MapTo]; !ok {
		return nil
	}
	switch m.Source {
	case SourceCredential, SourceSecret:
		return nil
	case SourceSchema:
		if text, _ := m.Value.(string); secrets.HasSecretRef(text) || secrets.HasCredentialRef(text) {
			return nil
		}
	}
	return ErrSSHCredentialNotFromStore
}
