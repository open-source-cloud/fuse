// Package telegram sends and manages messages through the official Telegram Bot API. Updates
// (messages, button callbacks) reach workflows through the webhook trigger, verified with the
// X-Telegram-Bot-Api-Secret-Token header (verify.type "token").
package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strconv"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the telegram package
const PackageID = "fuse/pkg/telegram"

const (
	defaultTimeout  = 30 * time.Second
	maxDownloadSize = 20 << 20 // the Bot API serves files up to 20 MB
)

// field maps a node input to a Bot API parameter
type field struct {
	input       string
	api         string
	typ         string
	required    bool
	description string
}

// spec describes one function: the Bot API method and the inputs it takes
type spec struct {
	id          string
	method      string
	fields      []field
	media       string // name of the media parameter that can be uploaded from the object store
	output      []workflow.ParameterSchema
	description string
}

var (
	chatID      = field{"chatId", "chat_id", "any", true, "Chat id (number) or @channel username"}
	text        = field{"text", "text", "string", true, "Message text"}
	parseMode   = field{"parseMode", "parse_mode", "string", false, "MarkdownV2, HTML or Markdown"}
	replyMarkup = field{"replyMarkup", "reply_markup", "map", false, "Keyboard, e.g. {\"inline_keyboard\": [[{\"text\": \"Yes\", \"callback_data\": \"yes\"}]]}"}
	replyTo     = field{"replyToMessageId", "reply_to_message_id", "int", false, "Message to reply to"}
	silent      = field{"disableNotification", "disable_notification", "bool", false, "Send without sound"}
	messageID   = field{"messageId", "message_id", "int", true, "Message id"}
	caption     = field{"caption", "caption", "string", false, "Caption"}

	messageOutput = []workflow.ParameterSchema{
		{Name: "messageId", Type: "int", Description: "Id of the sent or edited message"},
		{Name: "result", Type: "map", Description: "The Bot API result"},
	}
	okOutput = []workflow.ParameterSchema{
		{Name: "result", Type: "any", Description: "The Bot API result"},
	}
)

var specs = []spec{
	{id: "send-message", method: "sendMessage", fields: []field{chatID, text, parseMode, replyMarkup, replyTo, silent,
		{"disableLinkPreview", "link_preview_options", "bool", false, "Hide the link preview"}},
		output: messageOutput, description: "Send a text message"},
	{id: "send-photo", method: "sendPhoto", media: "photo", fields: []field{chatID, caption, parseMode, replyMarkup, replyTo, silent},
		output: messageOutput, description: "Send a photo"},
	{id: "send-document", method: "sendDocument", media: "document", fields: []field{chatID, caption, parseMode, replyMarkup, replyTo, silent},
		output: messageOutput, description: "Send a document"},
	{id: "edit-message-text", method: "editMessageText", fields: []field{chatID, messageID, text, parseMode, replyMarkup},
		output: messageOutput, description: "Edit the text of a sent message"},
	{id: "delete-message", method: "deleteMessage", fields: []field{chatID, messageID},
		output: okOutput, description: "Delete a message"},
	{id: "answer-callback-query", method: "answerCallbackQuery", fields: []field{
		{"callbackQueryId", "callback_query_id", "string", true, "callback_query.id from the update"},
		{"text", "text", "string", false, "Notification shown to the user"},
		{"showAlert", "show_alert", "bool", false, "Show an alert instead of a notification"}},
		output: okOutput, description: "Answer an inline button press"},
	{id: "delete-webhook", method: "deleteWebhook", fields: []field{
		{"dropPendingUpdates", "drop_pending_updates", "bool", false, "Drop queued updates"}},
		output: okOutput, description: "Remove the webhook, for example before using get-updates"},
	{id: "get-me", method: "getMe", output: okOutput, description: "Check the token and return the bot"},
}

// New creates the telegram package. store may be nil, then files are only sent by URL or file_id.
func New(store *files.Store) *workflow.Package {
	return NewWithAPI(store, DefaultAPIBase)
}

// NewWithAPI creates the telegram package against another Bot API base URL (a local Bot API
// server, or a test server).
func NewWithAPI(store *files.Store, apiBase string) *workflow.Package {
	t := &telegram{api: &client{base: apiBase, http: newHTTPClient()}, files: store}
	functions := make([]*workflow.PackagedFunction, 0, len(specs)+3)
	for _, s := range specs {
		functions = append(functions, workflow.NewFunction(s.id, s.metadata(), t.run(s)))
	}
	functions = append(functions,
		workflow.NewFunction("set-webhook", setWebhookMetadata(), t.setWebhook),
		workflow.NewFunction("get-updates", getUpdatesMetadata(), t.getUpdates),
		workflow.NewFunction("download-file", downloadMetadata(), t.downloadFile),
	)
	return workflow.NewPackage(PackageID, functions...)
}

type telegram struct {
	api   *client
	files *files.Store
}

func tokenParam() workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: "token", Type: "string", Required: true,
		Description: "Bot token from BotFather. Map it from a credential"}
}

func timeoutParam() workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: "timeout", Type: "int", Description: "Timeout in seconds", Default: 30}
}

func metadataWith(params, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{Parameters: output, Edges: []workflow.OutputEdgeMetadata{}},
	}
}

func (s spec) metadata() workflow.FunctionMetadata {
	params := []workflow.ParameterSchema{tokenParam()}
	if s.media != "" {
		params = append(params,
			workflow.ParameterSchema{Name: s.media, Type: "string",
				Description: "URL or Telegram file_id of the " + s.media + ". Or set file"},
			workflow.ParameterSchema{Name: "file", Type: "string",
				Description: "Object store key of the file to upload, relative to files/"},
		)
	}
	for _, f := range s.fields {
		p := workflow.ParameterSchema{Name: f.input, Type: f.typ, Required: f.required, Description: f.description}
		if f == parseMode {
			p = p.OneOf("MarkdownV2", "HTML", "Markdown")
		}
		params = append(params, p)
	}
	return metadataWith(append(params, timeoutParam()), s.output)
}

// params copies the set inputs to Bot API parameters.
func (s spec) params(input *workflow.FunctionInput) (map[string]any, error) {
	params := map[string]any{}
	for _, f := range s.fields {
		value := input.Get(f.input)
		if value == nil || value == "" {
			if f.required {
				return nil, fmt.Errorf("%s is required", f.input)
			}
			continue
		}
		if f.api == "link_preview_options" {
			if b, _ := value.(bool); b {
				params[f.api] = map[string]any{"is_disabled": true}
			}
			continue
		}
		if f.typ == "string" {
			value = input.GetStr(f.input)
		}
		params[f.api] = value
	}
	return params, nil
}

func (t *telegram) run(s spec) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		params, err := s.params(input)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		ctx, cancel := contextFor(input.GetInt("timeout"), defaultTimeout)
		defer cancel()

		var file *upload
		if s.media != "" {
			if file, err = t.media(ctx, s.media, input, params); err != nil {
				return workflow.NewFunctionResultError(err)
			}
		}
		result, err := t.api.call(ctx, input.GetStr("token"), s.method, params, file)
		if err != nil {
			return errorResult(err)
		}
		return workflow.NewFunctionResultSuccessWith(resultOutput(result)), nil
	}
}

// ErrMediaRequired is returned when neither the media URL/file_id nor a file key is set
var ErrMediaRequired = errors.New("set the photo or document (URL or file_id) or file (object store key)")

// media fills the media parameter with a URL or file_id, or reads the file to upload.
func (t *telegram) media(ctx context.Context, name string, input *workflow.FunctionInput, params map[string]any) (*upload, error) {
	if ref := input.GetStr(name); ref != "" {
		params[name] = ref
		return nil, nil
	}
	key := input.GetStr("file")
	if key == "" {
		return nil, ErrMediaRequired
	}
	data, err := t.files.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	return &upload{field: name, name: path.Base(key), data: data}, nil
}

func resultOutput(result any) map[string]any {
	out := map[string]any{"result": result}
	if m, ok := result.(map[string]any); ok {
		if id, ok := m["message_id"]; ok {
			out["messageId"] = id
		}
	}
	return out
}

// errorResult fails the node. A rate limit (429) carries retryAfter, so retries can wait.
func errorResult(err error) (workflow.FunctionResult, error) { //nolint:unparam // same shape as workflow.Function, returned directly
	out := map[string]any{"error": err.Error()}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		out["errorCode"] = apiErr.Code
		if apiErr.RetryAfter > 0 {
			out["retryAfter"] = apiErr.RetryAfter
		}
	}
	return workflow.NewFunctionResult(workflow.FunctionError, out), nil
}

func setWebhookMetadata() workflow.FunctionMetadata {
	return metadataWith([]workflow.ParameterSchema{
		tokenParam(),
		{Name: "url", Type: "string", Required: true, Description: "Public URL of the workflow's webhook, e.g. https://engine.example.com/v1/hooks/telegram/support"},
		{Name: "secretToken", Type: "string", Description: "Secret Telegram sends in X-Telegram-Bot-Api-Secret-Token. Generated when empty"},
		{Name: "allowedUpdates", Type: "[]string", Description: "Update types to receive, e.g. [\"message\", \"callback_query\"]"},
		{Name: "dropPendingUpdates", Type: "bool", Description: "Drop queued updates"},
		timeoutParam(),
	}, []workflow.ParameterSchema{
		{Name: "secretToken", Type: "string", Description: "The secret token in use. Save it as the webhook trigger's secret"},
		{Name: "result", Type: "any", Description: "The Bot API result"},
	})
}

// setWebhook points the bot at a workflow's webhook route. The secret token is returned (and
// redacted when it came from a credential) so the trigger can verify it.
func (t *telegram) setWebhook(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	url := input.GetStr("url")
	if url == "" {
		return workflow.NewFunctionResultError(errors.New("url is required"))
	}
	secretToken := input.GetStr("secretToken")
	if secretToken == "" {
		buf := make([]byte, 24)
		if _, err := rand.Read(buf); err != nil {
			return workflow.NewFunctionResultError(err)
		}
		secretToken = hex.EncodeToString(buf)
	}
	params := map[string]any{"url": url, "secret_token": secretToken}
	if updates := input.Get("allowedUpdates"); updates != nil {
		params["allowed_updates"] = updates
	}
	if drop, ok := input.Get("dropPendingUpdates").(bool); ok {
		params["drop_pending_updates"] = drop
	}
	ctx, cancel := contextFor(input.GetInt("timeout"), defaultTimeout)
	defer cancel()
	result, err := t.api.call(ctx, input.GetStr("token"), "setWebhook", params, nil)
	if err != nil {
		return errorResult(err)
	}
	out := map[string]any{"result": result, "secretToken": secretToken}
	if _, fromSecret := input.Get("secretToken").(interface{ Reveal() string }); fromSecret {
		out["secretToken"] = input.Get("secretToken")
	}
	return workflow.NewFunctionResultSuccessWith(out), nil
}

func getUpdatesMetadata() workflow.FunctionMetadata {
	return metadataWith([]workflow.ParameterSchema{
		tokenParam(),
		{Name: "offset", Type: "int", Description: "nextOffset from the previous call, to confirm earlier updates"},
		{Name: "limit", Type: "int", Description: "Maximum updates, 1 to 100", Default: 100},
		{Name: "wait", Type: "int", Description: "Long polling: seconds to wait for an update (0 to 50)", Default: 0},
		{Name: "allowedUpdates", Type: "[]string", Description: "Update types to receive"},
	}, []workflow.ParameterSchema{
		{Name: "updates", Type: "[]map", Description: "Updates, oldest first"},
		{Name: "count", Type: "int", Description: "Number of updates"},
		{Name: "nextOffset", Type: "int", Description: "Offset for the next call"},
	})
}

// getUpdates polls for updates, for local development when the engine has no public URL. It only
// works while the bot has no webhook.
func (t *telegram) getUpdates(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	wait := min(max(input.GetInt("wait"), 0), 50)
	params := map[string]any{"timeout": wait}
	if offset := input.GetInt("offset"); offset != 0 {
		params["offset"] = offset
	}
	if limit := input.GetInt("limit"); limit > 0 {
		params["limit"] = min(limit, 100)
	}
	if updates := input.Get("allowedUpdates"); updates != nil {
		params["allowed_updates"] = updates
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(wait)*time.Second+defaultTimeout)
	defer cancel()
	result, err := t.api.call(ctx, input.GetStr("token"), "getUpdates", params, nil)
	if err != nil {
		return errorResult(err)
	}
	updates, _ := result.([]any)
	if updates == nil {
		updates = []any{}
	}
	next := input.GetInt("offset")
	for _, u := range updates {
		if m, ok := u.(map[string]any); ok {
			if id, ok := m["update_id"].(float64); ok && int(id)+1 > next {
				next = int(id) + 1
			}
		}
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{
		"updates": updates, "count": len(updates), "nextOffset": next,
	}), nil
}

func downloadMetadata() workflow.FunctionMetadata {
	return metadataWith([]workflow.ParameterSchema{
		tokenParam(),
		{Name: "fileId", Type: "string", Required: true, Description: "file_id from a message (photo, document, voice, ...)"},
		{Name: "file", Type: "string", Description: "Object store key to save to. Default: telegram/<file_unique_id>/<name>"},
		timeoutParam(),
	}, []workflow.ParameterSchema{
		{Name: "file", Type: "string", Description: "Object store key of the saved file"},
		{Name: "size", Type: "int", Description: "Size in bytes"},
		{Name: "filePath", Type: "string", Description: "Telegram's file path"},
	})
}

// downloadFile saves a file sent to the bot in the object store (ADR-0019).
func (t *telegram) downloadFile(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	fileID := input.GetStr("fileId")
	if fileID == "" {
		return workflow.NewFunctionResultError(errors.New("fileId is required"))
	}
	ctx, cancel := contextFor(input.GetInt("timeout"), 2*time.Minute)
	defer cancel()
	token := input.GetStr("token")
	result, err := t.api.call(ctx, token, "getFile", map[string]any{"file_id": fileID}, nil)
	if err != nil {
		return errorResult(err)
	}
	meta, _ := result.(map[string]any)
	filePath, _ := meta["file_path"].(string)
	if filePath == "" {
		return workflow.NewFunctionResultError(errors.New("telegram getFile: no file_path (file too big for the Bot API?)"))
	}
	data, err := t.api.download(ctx, token, filePath, maxDownloadSize)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	key := input.GetStr("file")
	if key == "" {
		unique, _ := meta["file_unique_id"].(string)
		if unique == "" {
			unique = strconv.FormatInt(time.Now().UnixNano(), 36)
		}
		key = "telegram/" + unique + "/" + path.Base(filePath)
	}
	saved, err := t.files.Put(ctx, key, data)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"file": saved, "size": len(data), "filePath": filePath}), nil
}
