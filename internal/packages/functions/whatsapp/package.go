// Package whatsapp sends messages through the official WhatsApp Business Platform (Cloud API)
// and connects a WhatsApp Business account with Meta's Embedded Signup. Inbound messages and
// status updates reach workflows through the webhook trigger (challenge + X-Hub-Signature-256).
package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the whatsapp package
const PackageID = "fuse/pkg/whatsapp"

// ConnectFunctionID is the embedded signup function, which saves a credential
const ConnectFunctionID = "connect"

const (
	kindInteractive = "interactive"
	kindDocument    = "document"
)

const (
	defaultTimeout   = 30 * time.Second
	maxMediaDownload = 100 << 20 // documents can be up to 100 MB
	maxMediaUpload   = 100 << 20 // the Cloud API's largest media type (documents)
)

// CredentialSaver stores credential fields in the secret store (ADR-0031). The engine's
// CredentialService satisfies it.
type CredentialSaver interface {
	Save(cred *workflow.Credential, fieldValues map[string]string, environment string) (*workflow.Credential, error)
}

// Options are the engine services the package uses. Every field may be nil.
type Options struct {
	Files       *files.Store
	Credentials CredentialSaver
	APIBase     string // default DefaultAPIBase
	HTTPClient  *http.Client
}

type whatsapp struct {
	api   *client
	files *files.Store
	creds CredentialSaver
}

// New creates the whatsapp package.
func New(opts Options) *workflow.Package {
	if opts.APIBase == "" {
		opts.APIBase = DefaultAPIBase
	}
	httpClient := &http.Client{}
	if opts.HTTPClient != nil {
		copied := *opts.HTTPClient
		httpClient = &copied
	}
	// The bearer token goes on every request, so the client never follows a redirect to a host
	// it did not choose.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return ErrRedirect }
	opts.HTTPClient = httpClient
	w := &whatsapp{api: &client{base: opts.APIBase, http: opts.HTTPClient}, files: opts.Files, creds: opts.Credentials}
	return workflow.NewPackage(PackageID,
		workflow.NewFunction("send-text", sendMetadata(textParams), w.send(buildText)),
		workflow.NewFunction("send-template", sendMetadata(templateParams), w.send(buildTemplate)),
		workflow.NewFunction("send-media", sendMetadata(mediaParams), w.sendMedia),
		workflow.NewFunction("send-interactive", sendMetadata(interactiveParams), w.send(buildInteractive)),
		workflow.NewFunction("mark-read", markReadMetadata(), w.markRead),
		workflow.NewFunction("download-media", downloadMetadata(), w.downloadMedia),
		workflow.NewFunction(ConnectFunctionID, connectMetadata(), w.connect),
	)
}

func p(name, typ string, required bool, description string) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Required: required, Description: description}
}

func accountParams() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		p("token", "string", true, "Access token. Map it from the credential saved by connect"),
		p("phoneNumberId", "string", true, "Business phone number id. Map it from the same credential"),
		p("apiVersion", "string", false, "Graph API version (default "+DefaultAPIVersion+")"),
		{Name: "timeout", Type: "int", Description: "Timeout in seconds", Default: 30},
	}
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

var (
	toParam      = p("to", "string", true, "Recipient phone number with country code, e.g. 5541999999999")
	replyToParam = p("replyTo", "string", false, "Message id (wamid) to reply to")
	sendOutput   = []workflow.ParameterSchema{
		p("messageId", "string", false, "The wamid of the sent message"),
		p("waId", "string", false, "The number as WhatsApp writes it, which is the from of the answers"),
		p("result", "map", false, "The Graph API answer"),
	}
	textParams = []workflow.ParameterSchema{toParam,
		p("text", "string", true, "Message text (up to 4096 characters)"),
		p("previewUrl", "bool", false, "Show a preview of the first link"), replyToParam}
	templateParams = []workflow.ParameterSchema{toParam,
		p("template", "string", true, "Approved template name"),
		p("language", "string", true, "Template language code, exactly as approved (e.g. pt_BR, en_US)"),
		p("variables", "[]any", false, "Body variables {{1}}, {{2}}, ... in order. Use components for headers and buttons"),
		p("components", "[]map", false, "Raw template components, as in the Cloud API"), replyToParam}
	mediaParams = []workflow.ParameterSchema{toParam,
		{Name: "type", Type: "string", Validations: []string{"in=image,document,audio,video,sticker"}, Description: "image, document, audio, video or sticker", Default: "document"},
		p("link", "string", false, "Public URL of the media"),
		p("mediaId", "string", false, "Id of media already uploaded"),
		p("file", "string", false, "Object store key of the file to upload, relative to files/"),
		p("caption", "string", false, "Caption (image, video, document)"),
		p("filename", "string", false, "File name shown for a document"), replyToParam}
	interactiveParams = []workflow.ParameterSchema{toParam,
		p("body", "string", false, "Body text, used with buttons or sections"),
		p("buttons", "[]map", false, "Up to 3 reply buttons: [{\"id\": \"yes\", \"title\": \"Yes\"}]"),
		p("button", "string", false, "List button label, used with sections"),
		p("sections", "[]map", false, "List sections: [{\"title\": \"...\", \"rows\": [{\"id\": \"a\", \"title\": \"A\"}]}]"),
		p("header", "string", false, "Header text"),
		p("footer", "string", false, "Footer text"),
		p("interactive", "map", false, "Raw interactive object, used as is when set"), replyToParam}
)

func sendMetadata(params []workflow.ParameterSchema) workflow.FunctionMetadata {
	return metadataWith(append(accountParams(), params...), sendOutput)
}

type account struct {
	token, phoneNumberID, version string
}

func accountFrom(input *workflow.FunctionInput) (account, error) {
	a := account{token: input.GetStr("token"), phoneNumberID: input.GetStr("phoneNumberId"), version: input.GetStr("apiVersion")}
	if a.token == "" || a.phoneNumberID == "" {
		return a, errors.New("token and phoneNumberId are required: map them from the WhatsApp credential")
	}
	if err := checkID("phoneNumberId", a.phoneNumberID); err != nil {
		return a, err
	}
	return a, checkVersion(a.version)
}

func timeoutContext(input *workflow.FunctionInput, def time.Duration) (context.Context, context.CancelFunc) {
	d := def
	if s := input.GetInt("timeout"); s > 0 {
		d = time.Duration(s) * time.Second
	}
	return context.WithTimeout(context.Background(), d)
}

func required(input *workflow.FunctionInput, names ...string) error {
	for _, n := range names {
		if input.GetStr(n) == "" && input.Get(n) == nil {
			return fmt.Errorf("%s is required", n)
		}
	}
	return nil
}

// message builds the type specific part of a message payload
type message func(input *workflow.FunctionInput) (string, any, error)

func buildText(input *workflow.FunctionInput) (string, any, error) {
	if err := required(input, "text"); err != nil {
		return "", nil, err
	}
	preview, _ := input.Get("previewUrl").(bool)
	return "text", map[string]any{"body": input.GetStr("text"), "preview_url": preview}, nil
}

func buildTemplate(input *workflow.FunctionInput) (string, any, error) {
	if err := required(input, "template", "language"); err != nil {
		return "", nil, err
	}
	language := input.GetStr("language")
	tpl := map[string]any{"name": input.GetStr("template"), "language": map[string]any{"code": language}}
	if components := input.GetAnySliceOrDefault("components", nil); components != nil {
		tpl["components"] = components
	} else if vars := input.GetAnySliceOrDefault("variables", nil); len(vars) > 0 {
		params := make([]any, len(vars))
		for i, v := range vars {
			params[i] = map[string]any{"type": "text", "text": fmt.Sprint(v)}
		}
		tpl["components"] = []any{map[string]any{"type": "body", "parameters": params}}
	}
	return "template", tpl, nil
}

func buildInteractive(input *workflow.FunctionInput) (string, any, error) {
	raw, err := input.GetObject("interactive")
	if err != nil {
		return "", nil, err
	}
	if raw != nil {
		return kindInteractive, raw, nil
	}
	body := input.GetStr("body")
	if body == "" {
		return "", nil, errors.New("body is required (or set interactive)")
	}
	obj := map[string]any{"body": map[string]any{"text": body}}
	if h := input.GetStr("header"); h != "" {
		obj["header"] = map[string]any{"type": "text", "text": h}
	}
	if f := input.GetStr("footer"); f != "" {
		obj["footer"] = map[string]any{"text": f}
	}
	if buttons := input.GetAnySliceOrDefault("buttons", nil); len(buttons) > 0 {
		if len(buttons) > 3 {
			return "", nil, errors.New("at most 3 reply buttons; use sections for a list")
		}
		replies := make([]any, len(buttons))
		for i, b := range buttons {
			m, ok := b.(map[string]any)
			if !ok {
				return "", nil, errors.New("each button must be an object with id and title")
			}
			replies[i] = map[string]any{"type": "reply", "reply": map[string]any{"id": fmt.Sprint(m["id"]), "title": fmt.Sprint(m["title"])}}
		}
		obj["type"] = "button"
		obj["action"] = map[string]any{"buttons": replies}
		return kindInteractive, obj, nil
	}
	if sections := input.GetAnySliceOrDefault("sections", nil); len(sections) > 0 {
		label := input.GetStr("button")
		if label == "" {
			label = "Options"
		}
		obj["type"] = "list"
		obj["action"] = map[string]any{"button": label, "sections": sections}
		return kindInteractive, obj, nil
	}
	return "", nil, errors.New("set buttons, sections or interactive")
}

func (w *whatsapp) send(build message) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		acc, err := accountFrom(input)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		if err := required(input, "to"); err != nil {
			return workflow.NewFunctionResultError(err)
		}
		kind, content, err := build(input)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		ctx, cancel := timeoutContext(input, defaultTimeout)
		defer cancel()
		return w.post(ctx, acc, input, kind, content)
	}
}

func (w *whatsapp) post(ctx context.Context, acc account, input *workflow.FunctionInput, kind string, content any) (workflow.FunctionResult, error) {
	payload := map[string]any{
		"messaging_product": "whatsapp",
		"recipient_type":    "individual",
		"to":                strings.TrimPrefix(input.GetStr("to"), "+"),
		"type":              kind,
		kind:                content,
	}
	if reply := input.GetStr("replyTo"); reply != "" {
		payload["context"] = map[string]any{"message_id": reply}
	}
	var out map[string]any
	if err := w.api.postJSON(ctx, acc.token, w.api.endpoint(acc.version, acc.phoneNumberID, "messages"), payload, &out); err != nil {
		return errorResult(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{
		"result": out, "messageId": firstOf(out, "messages", "id"), "waId": firstOf(out, "contacts", "wa_id"),
	}), nil
}

// firstOf returns a field of the first item of a list in an answer, or empty text.
func firstOf(answer map[string]any, list, field string) string {
	items, _ := answer[list].([]any)
	if len(items) == 0 {
		return ""
	}
	item, _ := items[0].(map[string]any)
	value, _ := item[field].(string)
	return value
}

// errorResult fails the node with the Graph error code; rate limits are flagged as retryable.
func errorResult(err error) (workflow.FunctionResult, error) { //nolint:unparam // same shape as workflow.Function
	out := map[string]any{"error": err.Error()}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		out["errorCode"] = apiErr.Code
		out["retryable"] = apiErr.RateLimited()
		if apiErr.Code == codeOutsideWindow {
			out["outsideWindow"] = true
		}
	}
	return workflow.NewFunctionResult(workflow.FunctionError, out), nil
}

var mediaTypes = map[string]bool{"image": true, "document": true, "audio": true, "video": true, "sticker": true}

func (w *whatsapp) sendMedia(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	acc, err := accountFrom(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if err := required(input, "to"); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	kind := input.GetStr("type")
	if kind == "" {
		kind = kindDocument
	}
	if !mediaTypes[kind] {
		return workflow.NewFunctionResultError(fmt.Errorf("type must be image, document, audio, video or sticker, got %q", kind))
	}
	ctx, cancel := timeoutContext(input, 2*time.Minute)
	defer cancel()

	media := map[string]any{}
	switch {
	case input.GetStr("mediaId") != "":
		media["id"] = input.GetStr("mediaId")
	case input.GetStr("link") != "":
		media["link"] = input.GetStr("link")
	case input.GetStr("file") != "":
		key := input.GetStr("file")
		data, getErr := w.files.Get(ctx, key)
		if getErr != nil {
			return workflow.NewFunctionResultError(getErr)
		}
		if len(data) > maxMediaUpload {
			return workflow.NewFunctionResultError(fmt.Errorf("whatsapp: %s is larger than %d bytes", key, maxMediaUpload))
		}
		mimeType := mime.TypeByExtension(path.Ext(key))
		if mimeType == "" {
			mimeType = http.DetectContentType(data)
		}
		id, upErr := w.api.upload(ctx, acc.token, w.api.endpoint(acc.version, acc.phoneNumberID, "media"), path.Base(key), mimeType, data)
		if upErr != nil {
			return errorResult(upErr)
		}
		media["id"] = id
		if kind == kindDocument && input.GetStr("filename") == "" {
			media["filename"] = path.Base(key)
		}
	default:
		return workflow.NewFunctionResultError(errors.New("set link, mediaId or file"))
	}
	if c := input.GetStr("caption"); c != "" && kind != "audio" && kind != "sticker" {
		media["caption"] = c
	}
	if f := input.GetStr("filename"); f != "" && kind == kindDocument {
		media["filename"] = f
	}
	return w.post(ctx, acc, input, kind, media)
}

func markReadMetadata() workflow.FunctionMetadata {
	return metadataWith(append(accountParams(), p("messageId", "string", true, "wamid of the received message")),
		[]workflow.ParameterSchema{p("result", "map", false, "The Graph API answer")})
}

func (w *whatsapp) markRead(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	acc, err := accountFrom(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if err := required(input, "messageId"); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	ctx, cancel := timeoutContext(input, defaultTimeout)
	defer cancel()
	var out map[string]any
	err = w.api.postJSON(ctx, acc.token, w.api.endpoint(acc.version, acc.phoneNumberID, "messages"), map[string]any{
		"messaging_product": "whatsapp", "status": "read", "message_id": input.GetStr("messageId"),
	}, &out)
	if err != nil {
		return errorResult(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"result": out}), nil
}

func downloadMetadata() workflow.FunctionMetadata {
	return metadataWith([]workflow.ParameterSchema{
		p("token", "string", true, "Access token. Map it from the WhatsApp credential"),
		p("mediaId", "string", true, "Media id from an inbound message (image.id, document.id, ...)"),
		p("file", "string", false, "Object store key to save to. Default: whatsapp/<mediaId>/<name>"),
		p("apiVersion", "string", false, "Graph API version"),
		{Name: "timeout", Type: "int", Description: "Timeout in seconds", Default: 120},
	}, []workflow.ParameterSchema{
		p("file", "string", false, "Object store key of the saved media"),
		p("mimeType", "string", false, "MIME type"),
		p("size", "int", false, "Size in bytes"),
	})
}

// downloadMedia saves inbound media in the object store (ADR-0019). Media URLs expire after a few
// minutes, so this should run soon after the webhook arrives.
func (w *whatsapp) downloadMedia(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	token, mediaID := input.GetStr("token"), input.GetStr("mediaId")
	if token == "" || mediaID == "" {
		return workflow.NewFunctionResultError(errors.New("token and mediaId are required"))
	}
	if err := checkVersion(input.GetStr("apiVersion")); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if err := checkID("mediaId", mediaID); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if w.files == nil {
		return workflow.NewFunctionResultError(files.ErrNoStore)
	}
	ctx, cancel := timeoutContext(input, 2*time.Minute)
	defer cancel()
	var meta struct {
		URL      string `json:"url"`
		MimeType string `json:"mime_type"`
	}
	if err := w.api.get(ctx, token, w.api.endpoint(input.GetStr("apiVersion"), mediaID), nil, &meta); err != nil {
		return errorResult(err)
	}
	if meta.URL == "" {
		return workflow.NewFunctionResultError(errors.New("whatsapp: media has no url"))
	}
	data, contentType, err := w.api.fetch(ctx, token, meta.URL, maxMediaDownload)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	mimeType := meta.MimeType
	if mimeType == "" {
		mimeType = contentType
	}
	key := input.GetStr("file")
	if key == "" {
		ext := ""
		if exts, _ := mime.ExtensionsByType(strings.Split(mimeType, ";")[0]); len(exts) > 0 {
			ext = exts[0]
		}
		key = "whatsapp/" + mediaID + "/media" + ext
	}
	saved, err := w.files.Put(ctx, key, data)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"file": saved, "mimeType": mimeType, "size": len(data)}), nil
}
