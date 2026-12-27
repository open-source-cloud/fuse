package ai

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Accounts (ADR-0116). A node names a package and binds one account, and its agent gets the functions of the
// package as tools. The model never sees the credential, nor an input that decides where it is sent.

const (
	// maxAccounts caps the accounts one node may declare.
	maxAccounts = 32
	// maxShownAccountTools caps the functions an account adds when the model reads all of them on every turn.
	maxShownAccountTools = 64
	// agentFiles is where the functions of an account save the files they read, so that a model cannot
	// replace a file that something else relies on.
	agentFiles = "agent-files"
)

// accountName leaves room for the name of a function in the 64 characters of a tool name.
var accountName = regexp.MustCompile(`^[A-Za-z0-9-]{1,24}$`)

// agentAccount is one entry of the agent's accounts input.
type agentAccount struct {
	Name        string
	Package     string
	Bind        map[string]any
	Description string
	// Functions, when set, are the only ones the agent gets.
	Functions map[string]struct{}
}

// parseAccounts reads and validates the accounts input.
func parseAccounts(input *workflow.FunctionInput) ([]agentAccount, error) {
	raw := input.GetAnySliceOrDefault("accounts", nil)
	if len(raw) > maxAccounts {
		return nil, fmt.Errorf("accounts: at most %d entries", maxAccounts)
	}
	out := make([]agentAccount, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("accounts[%d]: must be an object", i)
		}
		a := agentAccount{}
		a.Name, _ = m["name"].(string)
		a.Package, _ = m["package"].(string)
		a.Description, _ = m["description"].(string)
		a.Bind, _ = m["bind"].(map[string]any)
		if !accountName.MatchString(a.Name) {
			return nil, fmt.Errorf("accounts[%d]: name must have 1 to 24 letters, digits or -", i)
		}
		if _, dup := seen[a.Name]; dup {
			return nil, fmt.Errorf("accounts[%d]: the name %s is used twice", i, a.Name)
		}
		seen[a.Name] = struct{}{}
		if a.Package = strings.Trim(a.Package, "/ "); a.Package == "" {
			return nil, fmt.Errorf("accounts[%d]: package is required, such as fuse/pkg/email", i)
		}
		if len(a.Bind) == 0 {
			return nil, fmt.Errorf("accounts[%d]: bind must be an object with at least one input", i)
		}
		if names, _ := m["functions"].([]any); len(names) > 0 {
			a.Functions = make(map[string]struct{}, len(names))
			for _, name := range names {
				text, _ := name.(string)
				a.Functions[text] = struct{}{}
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// loadAccounts offers the functions of each account. With toolSearch the model has to find them first.
func (e *agentExecutor) loadAccounts(ctx context.Context) error {
	for _, account := range e.accounts {
		names := make([]string, 0, len(account.Bind))
		for name := range account.Bind {
			names = append(names, name)
		}
		tools, err := e.tools.AccountTools(account.Package, names)
		if err != nil {
			return fmt.Errorf("account %q: %w", account.Name, err)
		}
		if tools, err = account.choose(tools); err != nil {
			return fmt.Errorf("account %q: %w", account.Name, err)
		}
		if !e.search && len(tools) > maxShownAccountTools {
			return fmt.Errorf("account %q: %s has %d functions, over the %d limit; set toolSearch or list the ones the agent needs in functions",
				account.Name, account.Package, len(tools), maxShownAccountTools)
		}
		resolved, err := e.resolveBinding(ctx, toolBinding{Function: account.Package, Bind: account.Bind})
		if err != nil {
			return fmt.Errorf("account %q: %w", account.Name, err)
		}
		for i := range tools {
			if err := e.addAccountTool(account, &tools[i], resolved); err != nil {
				return fmt.Errorf("account %q: %w", account.Name, err)
			}
		}
	}
	return nil
}

func (a *agentAccount) choose(tools []AccountTool) ([]AccountTool, error) {
	if a.Functions == nil {
		return tools, nil
	}
	chosen := make([]AccountTool, 0, len(a.Functions))
	for i := range tools {
		if _, ok := a.Functions[tools[i].Name]; ok {
			chosen = append(chosen, tools[i])
		}
	}
	if len(chosen) != len(a.Functions) {
		return nil, fmt.Errorf("functions names one that %s does not offer", a.Package)
	}
	return chosen, nil
}

func (e *agentExecutor) addAccountTool(account agentAccount, tool *AccountTool, resolved boundTool) error {
	d := tool.ToolDescriptor
	d.MangledName = account.Name + "_" + strings.ReplaceAll(tool.Name, "/", "_")
	if !bindingName.MatchString(d.MangledName) {
		return fmt.Errorf("%s makes a tool name longer than %d characters; use a shorter name", tool.Name, maxToolNameLen)
	}
	if e.findTool(d.MangledName) != nil {
		return fmt.Errorf("the name %s is already used by a tool", d.MangledName)
	}
	d.Description = fmt.Sprintf("%s, with the account %s. %s", d.Description, account.Name, account.Description)

	bt := boundTool{name: d.MangledName, written: map[string]any{}, values: map[string]any{}, secrets: resolved.secrets}
	for _, input := range tool.Binds {
		bt.written[input], bt.values[input] = account.Bind[input], resolved.values[input]
	}
	t := e.addFunctionTool(d)
	t.id = d.FunctionID + ":" + account.Name
	t.group = fmt.Sprintf("account %s: %s", account.Name, account.Package)
	t.hidden = e.search
	t.savesTo = tool.SavesTo
	if t.slow != nil {
		t.slow.bound, t.slow.secrets = bt.written, bt.secrets
	}
	if e.bound == nil {
		e.bound = make(map[string]boundTool)
	}
	e.bound[t.name] = bt
	return nil
}

var errFileName = errors.New("the file name must not be empty or have .. in it")

// placeFile keeps the file a function saves in the folder of this run.
func (t *agentTool) placeFile(args map[string]any, runID string) error {
	name, isText := args[t.savesTo].(string)
	if t.savesTo == "" || (args[t.savesTo] == nil) || (isText && name == "") {
		return nil
	}
	folder := agentFiles + "/" + runID + "/"
	name = strings.TrimPrefix(strings.TrimLeft(name, "/"), folder)
	if !isText || path.Clean("/"+name) != "/"+name || name == "" {
		return errFileName
	}
	args[t.savesTo] = folder + name
	return nil
}

// groupOf names the group of a tool in the description of tool_find.
func (t *agentTool) groupOf() string { return cmp.Or(t.group, path.Dir(t.function.FunctionID)) }
