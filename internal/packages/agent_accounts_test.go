package packages

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
)

// builtInTools has every built-in package, as the engine registers them.
func builtInTools(t *testing.T) *AgentToolRegistry {
	t.Helper()
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	for _, pkg := range NewInternal(nil, reg, nil).List() {
		reg.Register(pkg)
	}
	return NewAgentToolRegistry(reg)
}

// everyInput binds all inputs that the credential of a group has in one of its functions.
func everyInput(t *testing.T, tools *AgentToolRegistry, group string) []string {
	t.Helper()
	pkgs, err := tools.registry.List()
	require.NoError(t, err)
	found := map[string]bool{}
	for _, pkg := range pkgs {
		for id, fn := range pkg.Functions {
			if !strings.HasPrefix(id, group+"/") {
				continue
			}
			for _, input := range accountPackages[group].inputs {
				if _, has := fn.Metadata.Input.Parameters[input]; has {
					found[input] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// credentialWords are in the names of inputs that carry a credential.
var credentialWords = []string{"password", "secret", "token", "apikey", "accesskey", "privatekey", "passphrase", "connectionstring", "dsn", "serviceaccount", "accountkey"}

func TestAccountTools_EveryPackage(t *testing.T) {
	tools := builtInTools(t)
	for group, entry := range accountPackages {
		t.Run(group, func(t *testing.T) {
			bound := everyInput(t, tools, group)
			assert.ElementsMatch(t, entry.inputs, bound, "an input that no function has")

			offered, err := tools.AccountTools(group, bound)

			require.NoError(t, err)
			require.NotEmpty(t, offered)
			names := map[string]ai.AccountTool{}
			for _, tool := range offered {
				names[tool.Name] = tool
				properties := tool.Parameters["properties"].(map[string]any)
				for input := range properties {
					assert.NotContains(t, entry.inputs, input, tool.FunctionID)
					// The login of a page the browser opens belongs to the task, and not to the account.
					if strings.HasPrefix(tool.Name, "browser/") && input == "password" {
						continue
					}
					for _, word := range credentialWords {
						assert.NotContains(t, strings.ToLower(input), word, tool.FunctionID)
					}
				}
				if tool.SavesTo != "" {
					assert.Contains(t, properties, tool.SavesTo, tool.FunctionID)
				}
			}
			for _, name := range slices.Concat(entry.reads, entry.saves, entry.async) {
				assert.Contains(t, names, name, "a function that does not exist")
			}
			for _, never := range entry.never {
				for name := range names {
					assert.False(t, strings.HasPrefix(name, never), name)
				}
			}
		})
	}
}

// The list says what runs without asking a person. Read it again when it changes.
func TestAccountTools_WhatOnlyReads(t *testing.T) {
	tools := builtInTools(t)
	want := map[string][]string{
		"fuse/pkg/email":    nil,
		"fuse/pkg/gdrive":   {"get", "list"},
		"fuse/pkg/whatsapp": {"download-media"},
		"fuse/pkg/telegram": {"download-file", "get-me", "get-updates"},
		"fuse/pkg/aws":      {"s3-get", "s3-list"},
		"fuse/pkg/gcp":      {"storage-get", "storage-list"},
		"fuse/pkg/azure":    {"blob-get", "blob-list"},
		"fuse/pkg/sftp":     {"get", "list"},
		"fuse/pkg/sql":      {"find-rows", "query"},
		"fuse/pkg/resend": {
			"api/usage", "automations/get", "automations/get-run", "automations/list", "automations/list-runs", "broadcasts/get", "broadcasts/list",
			"broadcasts/list-clicked-links", "broadcasts/list-recipients", "contact-properties/get", "contact-properties/list", "contacts/get",
			"contacts/get-import", "contacts/list", "contacts/list-imports", "contacts/list-segments", "contacts/list-topics", "domains/get",
			"domains/list", "emails/get", "emails/get-attachment", "emails/list", "emails/list-attachments", "emails/metrics", "events/get",
			"events/list", "inboxes/get", "inboxes/list", "inboxes/list-drafts", "inboxes/list-emails", "inboxes/list-labels", "inboxes/list-threads",
			"inboxes/search-threads", "received/get", "received/get-attachment", "received/list", "received/list-attachments", "segments/get",
			"segments/list", "segments/list-contacts", "suppressions/get", "suppressions/list", "templates/get", "templates/list", "topics/get", "topics/list",
		},
	}
	for group, reads := range want {
		t.Run(group, func(t *testing.T) {
			offered, err := tools.AccountTools(group, everyInput(t, tools, group))
			require.NoError(t, err)
			var got []string
			for _, tool := range offered {
				if tool.Effect == ai.EffectNone {
					got = append(got, tool.Name)
				}
			}
			assert.ElementsMatch(t, reads, got)
		})
	}
}

func TestAccountTools_Refused(t *testing.T) {
	tools := builtInTools(t)
	tests := []struct {
		name, group string
		bound       []string
		want        string
	}{
		{"commands on a server", "fuse/pkg/ssh", []string{"password"}, "takes no account"},
		{"without a credential the account of the engine would answer", "fuse/pkg/aws", []string{"region"}, "accessKeyId and secretAccessKey"},
		{"half a credential", "fuse/pkg/gdrive", []string{"clientId", "clientSecret"}, "serviceAccountJson, or clientId"},
		{"a required input left out", "fuse/pkg/telegram", []string{"chatId"}, `needs "token" bound`},
		{"an input nobody has", "fuse/pkg/email", []string{"host", "nope"}, `no input "nope"`},
		{"keys of the account", "fuse/pkg/resend/api-keys", []string{"apiKey"}, "cannot"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tools.AccountTools(tt.group, tt.bound)
			require.Error(t, err)
			if tt.want != "cannot" {
				assert.ErrorContains(t, err, tt.want)
			}
		})
	}
}

func TestAccountTools_OnePackageOfAGroup(t *testing.T) {
	offered, err := builtInTools(t).AccountTools("fuse/pkg/resend/emails", []string{"apiKey"})

	require.NoError(t, err)
	send := offered[slices.IndexFunc(offered, func(tool ai.AccountTool) bool { return tool.Name == "send" })]
	assert.Equal(t, ai.EffectActs, send.Effect)
	assert.Equal(t, []string{"apiKey"}, send.Binds)
}

func TestTools_TheirEffect(t *testing.T) {
	tools := builtInTools(t)
	for _, tool := range tools.ListTools() {
		want := ai.EffectNone
		if tool.FunctionID == "fuse/pkg/http/request" {
			want = ai.EffectByMethod
		}
		assert.Equal(t, want, tool.Effect, tool.FunctionID)
	}
	child, err := tools.BoundTool(system.SubWorkflowFullFunctionID, []string{"schemaId"})
	require.NoError(t, err)
	assert.Equal(t, ai.EffectActs, child.Effect)
}
