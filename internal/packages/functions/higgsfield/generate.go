package higgsfield

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// States of a generation
const (
	stateCompleted = "completed"
	stateFailed    = "failed"
	stateRefused   = "nsfw"
	stateCanceled  = "canceled"
)

const (
	// maxTries is how many generations are started while Higgsfield fails to make one. A failed one is
	// not charged.
	maxTries = 3
	// uploadsFolder keeps the addresses of uploaded files, by step.
	uploadsFolder = "higgsfield/uploads/"
	cancelTimeout = 15 * time.Second
)

var (
	errKey     = errors.New("apiKey must be the key id and the key secret, joined by a colon: map it from a credential")
	errModel   = errors.New("model must be the endpoint ID of a model, such as meta/muse-image-2.0/text-to-image")
	errMaxUSD  = errors.New("maxUsd is required: the most this generation may cost, in US dollars")
	errRefused = errors.New("higgsfield's moderation refused the request or its result, which is not charged")
	errNoFiles = errors.New("higgsfield finished without a file")
	errPrice   = errors.New("higgsfield did not tell the price")
)

var modelPattern = regexp.MustCompile(`^[A-Za-z0-9][\w.-]*(/[A-Za-z0-9][\w.-]*)+$`)

// job is one generation of a node.
type job struct {
	*client
	model string
	body  map[string]any
	step  string
}

func (h *higgsfieldPkg) estimate(ctx context.Context, execInfo *workflow.ExecutionInfo) (map[string]any, error) {
	j, err := h.newJob(ctx, execInfo)
	if err != nil {
		return nil, err
	}
	usd, err := j.price(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"usd": usd}, nil
}

func (h *higgsfieldPkg) generate(ctx context.Context, execInfo *workflow.ExecutionInfo) (map[string]any, error) {
	limit, err := apikit.Value(workflow.ParameterSchema{Name: "maxUsd", Type: apikit.TypeFloat}, execInfo.Input.Get("maxUsd"))
	if err != nil {
		return nil, err
	}
	maxUSD, err := number(limit)
	if err != nil || maxUSD <= 0 {
		return nil, errMaxUSD
	}
	// Looked at first, so that nothing is paid for that cannot be saved.
	output := strings.TrimSpace(execInfo.Input.GetStr("output"))
	if _, err := h.Files.Exists(ctx, output); err != nil {
		return nil, fmt.Errorf("output: %w", err)
	}
	j, err := h.newJob(ctx, execInfo)
	if err != nil {
		return nil, err
	}
	usd, err := j.price(ctx)
	if err != nil {
		return nil, err
	}
	if usd > maxUSD {
		return nil, fmt.Errorf("the generation costs US$ %v, more than maxUsd (%v): nothing was made", usd, maxUSD)
	}
	id, results, err := j.make(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := j.save(ctx, results, output)
	if err != nil {
		return nil, fmt.Errorf("%w (request %s): run the step again to save it without paying twice", err, id)
	}
	return map[string]any{"file": keys[0], "files": keys, "usd": usd, "requestId": id}, nil
}

func number(v any) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case int:
		return float64(n), nil
	default:
		return 0, errMaxUSD
	}
}

// newJob reads the inputs both functions share, and uploads the files.
func (h *higgsfieldPkg) newJob(ctx context.Context, execInfo *workflow.ExecutionInfo) (*job, error) {
	input := execInfo.Input
	key := strings.TrimSpace(input.GetStr("apiKey"))
	if id, secret, ok := strings.Cut(key, ":"); !ok || id == "" || secret == "" {
		return nil, errKey
	}
	model := strings.Trim(strings.TrimSpace(input.GetStr("model")), "/")
	if !modelPattern.MatchString(model) {
		return nil, errModel
	}
	body, err := object(input, "params")
	if err != nil {
		return nil, err
	}
	if prompt := input.GetStr("prompt"); prompt != "" {
		body["prompt"] = prompt
	}
	sources, err := object(input, "files")
	if err != nil {
		return nil, err
	}
	j := &job{client: &client{higgsfieldPkg: h, apiKey: key}, model: model, body: body, step: execInfo.StepKey}
	if j.step == "" {
		j.step = uuid.NewString()
	}
	if len(sources) == 0 {
		return j, nil
	}
	addresses, err := j.upload(ctx, sources)
	if err != nil {
		return nil, err
	}
	maps.Copy(j.body, addresses)
	return j, nil
}

// object reads an input that is an object, and returns a copy of it.
func object(input *workflow.FunctionInput, name string) (map[string]any, error) {
	value, err := apikit.Value(workflow.ParameterSchema{Name: name, Type: apikit.TypeMap}, input.Get(name))
	if err != nil {
		return nil, err
	}
	fields := map[string]any{}
	switch value := value.(type) {
	case map[string]any:
		maps.Copy(fields, value)
	case map[string]string:
		for k, v := range value {
			fields[k] = v
		}
	}
	return fields, nil
}

// price asks what the generation costs. It is free, and makes nothing.
func (j *job) price(ctx context.Context) (float64, error) {
	var answer struct {
		USD json.RawMessage `json:"usd"`
	}
	if err := j.do(ctx, call{method: http.MethodPost, address: j.BaseURL + "/estimate/" + j.model, body: j.body}, &answer); err != nil {
		return 0, fmt.Errorf("ask the price: %w", err)
	}
	usd, err := strconv.ParseFloat(strings.Trim(string(answer.USD), `"`), 64)
	if err != nil || usd < 0 {
		return 0, errPrice
	}
	return usd, nil
}

// upload sends the files and returns their addresses. A step that runs again must ask for the same
// generation, address by address, or Higgsfield refuses its key. So the addresses are kept in the
// store before the generation starts.
func (j *job) upload(ctx context.Context, sources map[string]any) (map[string]any, error) {
	asked, err := json.Marshal(sources)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte(j.step+"\n"), asked...))
	record := uploadsFolder + hex.EncodeToString(sum[:16]) + ".json"
	addresses := map[string]any{}
	data, err := j.Files.Get(ctx, record)
	if err == nil {
		return addresses, json.Unmarshal(data, &addresses)
	}
	if !errors.Is(err, files.ErrNotFound) {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if addresses[name], err = j.uploadParam(ctx, sources[name]); err != nil {
			return nil, fmt.Errorf("files.%s: %w", name, err)
		}
	}
	if data, err = json.Marshal(addresses); err != nil {
		return nil, err
	}
	_, err = j.Files.Put(ctx, record, data)
	return addresses, err
}

// uploadParam sends one file, or a list of files.
func (j *job) uploadParam(ctx context.Context, value any) (any, error) {
	if key, ok := value.(string); ok {
		return j.uploadFile(ctx, key)
	}
	keys, err := apikit.List(value)
	if err != nil {
		return nil, errors.New("must be a file key or a list of file keys")
	}
	addresses := make([]string, len(keys))
	for i, item := range keys {
		key, ok := item.(string)
		if !ok {
			return nil, errors.New("must be a file key or a list of file keys")
		}
		if addresses[i], err = j.uploadFile(ctx, key); err != nil {
			return nil, err
		}
	}
	return addresses, nil
}

func (j *job) uploadFile(ctx context.Context, key string) (string, error) {
	data, err := j.Files.Get(ctx, key)
	if err != nil {
		return "", err
	}
	contentType, err := uploadType(data)
	if err != nil {
		return "", fmt.Errorf("%s: %w", key, err)
	}
	var slot struct {
		Public  string            `json:"public_url"`
		Upload  string            `json:"upload_url"`
		Headers map[string]string `json:"upload_headers"`
	}
	r := call{method: http.MethodPost, address: j.BaseURL + "/files/generate-upload-url", body: map[string]string{"content_type": contentType}}
	if err := j.do(ctx, r, &slot); err != nil {
		return "", err
	}
	address, err := j.encrypted(slot.Upload)
	if err != nil {
		return "", err
	}
	if slot.Public == "" {
		return "", errAddress
	}
	return slot.Public, j.repeat(ctx, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, address, bytes.NewReader(data))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", contentType)
		for name, value := range slot.Headers {
			req.Header.Set(name, value)
		}
		res, err := j.send(req)
		if err != nil {
			return err
		}
		return res.Body.Close()
	})
}

// uploadType tells the type of a file from its first bytes, among the ones Higgsfield takes.
func uploadType(data []byte) (string, error) {
	switch found := http.DetectContentType(data); found {
	case "image/jpeg", "image/png", "image/webp", "image/gif", "video/mp4":
		return found, nil
	case "audio/wave":
		return "audio/wav", nil
	default:
		return "", fmt.Errorf("higgsfield takes PNG, JPEG, WebP, GIF, WAV and MP4 files, not %s", found)
	}
}

// request is what Higgsfield tells about a generation.
type request struct {
	ID     string `json:"request_id"`
	State  string `json:"status"`
	Error  any    `json:"error"`
	Status string `json:"status_url"`
	Cancel string `json:"cancel_url"`
}

// make starts the generation and waits for its files. Each try has a key of its own made from the
// step, so a step that runs again passes by the tries that failed and gets the one that was charged.
func (j *job) make(ctx context.Context) (id string, results []string, err error) {
	for try := 1; ; try++ {
		var started request
		r := call{method: http.MethodPost, address: j.BaseURL + "/" + j.model, body: j.body, key: j.step + "-" + strconv.Itoa(try)}
		if err := j.do(ctx, r, &started); err != nil {
			return "", nil, err
		}
		state, answer, err := j.wait(ctx, started)
		if err != nil {
			return "", nil, fmt.Errorf("%w (request %s)", err, started.ID)
		}
		if state == stateCompleted {
			if results = addressesIn(answer); len(results) == 0 {
				return "", nil, fmt.Errorf("%w (request %s)", errNoFiles, started.ID)
			}
			return started.ID, results, nil
		}
		if state == stateRefused {
			return "", nil, fmt.Errorf("%w (request %s)", errRefused, started.ID)
		}
		if try == maxTries {
			reason, _ := answer["error"].(string)
			return "", nil, fmt.Errorf("higgsfield could not make it in %d tries, which are not charged: %s %s (request %s)", maxTries, state, reason, started.ID)
		}
	}
}

// wait looks at the generation until it ends. When the time is over it takes back a generation that
// has not started, which is then not charged.
func (j *job) wait(ctx context.Context, started request) (state string, answer map[string]any, err error) {
	address, err := j.ours(started.Status)
	if err != nil {
		return "", nil, err
	}
	every := j.PollEvery
	for {
		answer = map[string]any{}
		if err = j.do(ctx, call{method: http.MethodGet, address: address}, &answer); err != nil {
			break
		}
		switch state, _ = answer["status"].(string); state {
		case stateCompleted, stateFailed, stateRefused, stateCanceled:
			return state, answer, nil
		}
		if err = j.sleep(ctx, every); err != nil {
			break
		}
		every = min(every*3/2, 5*j.PollEvery)
	}
	if ctx.Err() == nil {
		return "", nil, err
	}
	if j.cancel(ctx, started) {
		return "", nil, fmt.Errorf("%w: it was still waiting in line, and was canceled without a charge", context.Cause(ctx))
	}
	return "", nil, fmt.Errorf("%w: it goes on there, and running the step again gets the result", context.Cause(ctx))
}

func (j *job) cancel(ctx context.Context, started request) bool {
	address, err := j.ours(started.Cancel)
	if err != nil {
		return false
	}
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer stop()
	return j.do(ctx, call{method: http.MethodPost, address: address}, nil) == nil
}

// addressesIn returns the files of a finished generation. Each kind of model has a field of its
// own: images, video, audio, or others such as zip.
func addressesIn(answer map[string]any) []string {
	var found []string
	add := func(v any) {
		if file, ok := v.(map[string]any); ok {
			if address, _ := file["url"].(string); address != "" && !slices.Contains(found, address) {
				found = append(found, address)
			}
		}
	}
	names := slices.Sorted(maps.Keys(answer))
	first := []string{"video", "images", "audio"}
	for _, name := range append(first, names...) {
		if list, ok := answer[name].([]any); ok {
			for _, item := range list {
				add(item)
			}
			continue
		}
		add(answer[name])
	}
	return found
}

// save copies the files to the store, because Higgsfield deletes them after some days.
func (j *job) save(ctx context.Context, addresses []string, output string) ([]string, error) {
	base := output
	if _, known := contentTypes[strings.ToLower(path.Ext(output))]; known {
		base = strings.TrimSuffix(output, path.Ext(output))
	}
	keys := make([]string, len(addresses))
	for i, address := range addresses {
		name := base
		if len(addresses) > 1 {
			name += "-" + strconv.Itoa(i+1)
		}
		err := j.repeat(ctx, func() (err error) {
			keys[i], err = j.saveFile(ctx, address, name)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("save the file: %w", err)
		}
	}
	return keys, nil
}

func (j *job) saveFile(ctx context.Context, address, name string) (string, error) {
	address, err := j.encrypted(address)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	res, err := j.send(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	return j.Files.PutStream(ctx, name+extension(req.URL.Path, res.Header.Get("Content-Type")), res.Body)
}

// contentTypes are the extensions a file may get, and the types that lead to them.
var contentTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "", ".webp": "image/webp", ".gif": "image/gif",
	".mp4": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".wav": "audio/wav", ".m4a": "audio/mp4", ".flac": "audio/flac", ".ogg": "audio/ogg",
	".zip": "application/zip", ".fbx": "", ".glb": "model/gltf-binary", ".ply": "", ".jsx": "",
}

// extension tells the extension of a file from its address, or else from its type.
func extension(address, contentType string) string {
	ext := strings.ToLower(path.Ext(address))
	if _, known := contentTypes[ext]; known {
		return ext
	}
	contentType, _, _ = strings.Cut(contentType, ";")
	for ext, typ := range contentTypes {
		if typ != "" && typ == strings.TrimSpace(contentType) {
			return ext
		}
	}
	return ""
}
