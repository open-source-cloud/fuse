package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	pdfengine "github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	maxDatalabResponse = 128 << 20
	maxAttempts        = 5
	statusComplete     = "complete"
	statusFailed       = "failed"
)

var (
	// ErrAPIKeyRequired is returned when a datalab function has no key
	ErrAPIKeyRequired = errors.New("apiKey is required: map it from a credential")
	// ErrBadMode is returned for an unknown mode
	ErrBadMode = errors.New("mode must be lite, fast, balanced or accurate")
	// ErrBadExtractMode is returned for an unknown extraction mode
	ErrBadExtractMode = errors.New("mode must be fast, balanced or accurate")
	// ErrSchemaRequired is returned when datalab-extract has no schema
	ErrSchemaRequired = errors.New("schema is required: a JSON Schema object")
	// ErrPagesNeedPDF is returned when pages is set for a file that is not a PDF
	ErrPagesNeedPDF = errors.New("pages can only be set for a PDF")
	// ErrDatalabURL is returned when Datalab points to an address the engine does not trust
	ErrDatalabURL = errors.New("datalab returned an unexpected address")
	// ErrDatalabTooLarge is returned when a result is too large
	ErrDatalabTooLarge = fmt.Errorf("the datalab result is larger than %d bytes", maxDatalabResponse)
)

// datalabPage matches the line Datalab writes before each page with paginate=true.
var datalabPage = regexp.MustCompile(`(?m)^\{(\d+)\}-{40,}[ \t]*$`)

func datalabParams(extra ...workflow.ParameterSchema) []workflow.ParameterSchema {
	key := pdf.Param("apiKey", "string", "Datalab API key. Map it from a credential", nil)
	key.Required = true
	return append([]workflow.ParameterSchema{key, pdf.FileParam, pdf.ContentParam, pdf.PagesParam}, extra...)
}

func datalabMetadata() workflow.FunctionMetadata {
	return pdf.Metadata(datalabParams(
		pdf.Param("mode", "string", "lite, fast, balanced (default) or accurate", "balanced").OneOf("lite", "fast", "balanced", "accurate"),
		pdf.OutputParam, pdf.PageMarkersParam,
	), []workflow.ParameterSchema{
		pdf.Param("markdown", "string", "The pages as Markdown", nil),
		pdf.Param("pages", "[]any", "Pages: page and markdown", nil),
		pdf.Param("pageCount", "int", "Pages Datalab read", nil),
		pdf.Param("qualityScore", "float64", "Datalab's parse quality score, 0 to 5, when it sends one", nil),
		pdf.Param("costCents", "float64", "Cost in US cents, when Datalab sends it", nil),
		pdf.Param("requestId", "string", "Datalab's id of the job", nil),
		pdf.Param("size", "int", "Size of the text in bytes", nil),
		pdf.Param("file", "string", "Key the text was written to, when output is set", nil),
	})
}

func datalabExtractMetadata() workflow.FunctionMetadata {
	return pdf.Metadata(datalabParams(
		workflow.ParameterSchema{Name: "schema", Type: "map[string]any", Required: true, Description: "JSON Schema of the data to extract"},
		pdf.Param("mode", "string", "fast, balanced (default) or accurate", "balanced").OneOf("fast", "balanced", "accurate"),
	), []workflow.ParameterSchema{
		pdf.Param("data", "map[string]any", "The extracted data", nil),
		pdf.Param("pageCount", "int", "Pages Datalab read", nil),
		pdf.Param("costCents", "float64", "Cost in US cents, when Datalab sends it", nil),
		pdf.Param("requestId", "string", "Datalab's id of the job", nil),
	})
}

func (o *ocrPkg) datalab(ctx context.Context, execInfo *workflow.ExecutionInfo) (map[string]any, error) {
	input := execInfo.Input
	mode, err := modeInput(input, ErrBadMode, "lite", "fast", "balanced", "accurate")
	if err != nil {
		return nil, err
	}
	res, out, err := o.datalabJob(ctx, input, "/convert", map[string]string{
		"output_format": "markdown",
		"mode":          mode,
		"paginate":      "true",
		// The engine keeps only the text, so the pictures would be paid for and thrown away.
		"disable_image_extraction": "true",
	})
	if err != nil {
		return nil, err
	}
	if res.QualityScore != nil {
		out["qualityScore"] = *res.QualityScore
	}
	pages := splitDatalabPages(res.Markdown)
	if pages == nil {
		_, err := pdf.SaveText(ctx, o.Files, input, "markdown", res.Markdown, out)
		return out, err
	}
	return out, pdf.TextResult(ctx, o.Files, input, "markdown", pages, out)
}

func (o *ocrPkg) datalabExtract(ctx context.Context, execInfo *workflow.ExecutionInfo) (map[string]any, error) {
	input := execInfo.Input
	mode, err := modeInput(input, ErrBadExtractMode, "fast", "balanced", "accurate")
	if err != nil {
		return nil, err
	}
	schema, err := schemaInput(input)
	if err != nil {
		return nil, err
	}
	res, out, err := o.datalabJob(ctx, input, "/extract", map[string]string{"page_schema": schema, "extraction_mode": mode})
	if err != nil {
		return nil, err
	}
	data, err := extractedData(res.Extraction)
	if err != nil {
		return nil, err
	}
	out["data"] = data
	return out, nil
}

func modeInput(input *workflow.FunctionInput, invalid error, allowed ...string) (string, error) {
	mode := strings.ToLower(input.GetStr("mode"))
	if mode == "" {
		return "balanced", nil
	}
	for _, m := range allowed {
		if m == mode {
			return mode, nil
		}
	}
	return "", invalid
}

func schemaInput(input *workflow.FunctionInput) (string, error) {
	switch v := input.Get("schema").(type) {
	case map[string]any:
		if len(v) > 0 {
			b, err := json.Marshal(v)
			return string(b), err
		}
	case string:
		var obj map[string]any
		if json.Unmarshal([]byte(v), &obj) == nil && len(obj) > 0 {
			return v, nil
		}
	}
	return "", ErrSchemaRequired
}

// extractedData reads extraction_schema_json, which is JSON inside a string.
func extractedData(raw json.RawMessage) (map[string]any, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		raw = json.RawMessage(text)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil || data == nil {
		return nil, errors.New("datalab returned no extracted data")
	}
	return data, nil
}

func splitDatalabPages(markdown string) []pdf.PageText {
	marks := datalabPage.FindAllStringSubmatchIndex(markdown, -1)
	if len(marks) == 0 {
		return nil
	}
	pages := make([]pdf.PageText, 0, len(marks))
	for i, m := range marks {
		end := len(markdown)
		if i+1 < len(marks) {
			end = marks[i+1][0]
		}
		n, err := strconv.Atoi(markdown[m[2]:m[3]])
		if err != nil {
			return nil
		}
		pages = append(pages, pdf.PageText{Page: n + 1, Text: strings.TrimSpace(markdown[m[1]:end])})
	}
	return pages
}

// datalabResult is the answer of a finished job. Fields not listed here are ignored.
type datalabResult struct {
	Status       string          `json:"status"`
	Success      *bool           `json:"success"`
	Error        string          `json:"error"`
	Markdown     string          `json:"markdown"`
	Extraction   json.RawMessage `json:"extraction_schema_json"`
	PageCount    int             `json:"page_count"`
	QualityScore *float64        `json:"parse_quality_score"`
	Cost         *struct {
		FinalCents *float64 `json:"final_cost_cents"`
	} `json:"cost_breakdown"`
	// ResultURL is set instead of the content for some results. It is signed and takes no key.
	ResultURL string `json:"result_url"`
}

func (r *datalabResult) failure() error {
	if r.Status == statusFailed || (r.Success != nil && !*r.Success) {
		if r.Error == "" {
			return errors.New("datalab could not process the file")
		}
		return fmt.Errorf("datalab: %s", r.Error)
	}
	return nil
}

// datalabJob sends the file, waits for the result and starts the function output with what every
// job has.
func (o *ocrPkg) datalabJob(ctx context.Context, input *workflow.FunctionInput, endpoint string, fields map[string]string) (*datalabResult, map[string]any, error) {
	key := input.GetStr("apiKey")
	if key == "" {
		return nil, nil, ErrAPIKeyRequired
	}
	data, err := pdf.Load(ctx, o.Files, input)
	if err != nil {
		return nil, nil, err
	}
	if pages := pdf.PagesInput(input); pages != "" {
		if fields["page_range"], err = o.datalabPageRange(ctx, data, pages); err != nil {
			return nil, nil, err
		}
	}
	name := path.Base(input.GetStr("file"))
	if name == "." || name == "/" {
		name = "document"
		if isPDF(data) {
			name = "document.pdf"
		}
	}
	id, checkURL, err := o.submit(ctx, key, endpoint, name, data, fields)
	if err != nil {
		return nil, nil, err
	}
	res, err := o.wait(ctx, key, checkURL)
	if err != nil {
		return nil, nil, fmt.Errorf("%w (request %s)", err, id)
	}
	out := map[string]any{"requestId": id, "pageCount": res.PageCount}
	if res.Cost != nil && res.Cost.FinalCents != nil {
		out["costCents"] = *res.Cost.FinalCents
	}
	return res, out, nil
}

// datalabPageRange turns a 1 based selection into Datalab's 0 based one.
func (o *ocrPkg) datalabPageRange(ctx context.Context, data []byte, spec string) (string, error) {
	if !isPDF(data) {
		return "", ErrPagesNeedPDF
	}
	var list []string
	err := o.Engine.Read(ctx, data, "", func(_ context.Context, doc *pdfengine.Document) error {
		pages, err := pdfengine.ParsePages(spec, doc.PageCount())
		for _, p := range pages {
			list = append(list, strconv.Itoa(p))
		}
		return err
	})
	return strings.Join(list, ","), err
}

func (o *ocrPkg) submit(ctx context.Context, key, endpoint, name string, data []byte, fields map[string]string) (id, checkURL string, err error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := form.WriteField(k, v); err != nil {
			return "", "", err
		}
	}
	// CreateFormFile would label a PDF as a generic file.
	part, err := form.CreatePart(fileHeader(name, data))
	if err != nil {
		return "", "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", "", err
	}
	if err := form.Close(); err != nil {
		return "", "", err
	}
	var started struct {
		Success  *bool  `json:"success"`
		Error    string `json:"error"`
		ID       string `json:"request_id"`
		CheckURL string `json:"request_check_url"`
	}
	err = o.call(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.DatalabBase+endpoint, bytes.NewReader(body.Bytes()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("X-API-Key", key)
		return req, nil
	}, false, &started)
	if err != nil {
		return "", "", err
	}
	if started.Success != nil && !*started.Success {
		return "", "", fmt.Errorf("datalab: %s", started.Error)
	}
	if !o.isDatalab(started.CheckURL) {
		return "", "", ErrDatalabURL
	}
	return started.ID, started.CheckURL, nil
}

func fileHeader(name string, data []byte) map[string][]string {
	contentType := http.DetectContentType(data)
	if isPDF(data) {
		contentType = "application/pdf"
	}
	name = strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "").Replace(name)
	return map[string][]string{
		"Content-Disposition": {fmt.Sprintf(`form-data; name="file"; filename="%s"`, name)},
		"Content-Type":        {contentType},
	}
}

// isDatalab reports whether the key may be sent to an address: only to the API's own host.
func (o *ocrPkg) isDatalab(address string) bool {
	base, err := url.Parse(o.DatalabBase)
	if err != nil {
		return false
	}
	u, err := url.Parse(address)
	return err == nil && u.Scheme == base.Scheme && u.Host == base.Host && u.User == nil
}

// wait checks the job until it ends.
func (o *ocrPkg) wait(ctx context.Context, key, checkURL string) (*datalabResult, error) {
	every := o.PollEvery
	for {
		res := &datalabResult{}
		if err := o.get(ctx, checkURL, key, res); err != nil {
			return nil, err
		}
		if err := res.failure(); err != nil {
			return nil, err
		}
		if res.Status == statusComplete {
			return o.follow(ctx, res)
		}
		if err := sleep(ctx, every); err != nil {
			return nil, err
		}
		every = min(every*3/2, 10*o.PollEvery)
	}
}

// follow fetches a result that Datalab keeps in a separate file.
func (o *ocrPkg) follow(ctx context.Context, res *datalabResult) (*datalabResult, error) {
	if res.ResultURL == "" {
		return res, nil
	}
	if u, err := url.Parse(res.ResultURL); err != nil || (u.Scheme != "https" && !o.isDatalab(res.ResultURL)) {
		return nil, ErrDatalabURL
	}
	full := &datalabResult{}
	if err := o.get(ctx, res.ResultURL, "", full); err != nil {
		return nil, err
	}
	return full, full.failure()
}

func (o *ocrPkg) get(ctx context.Context, address, key string, into any) error {
	return o.call(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err == nil && key != "" {
			req.Header.Set("X-API-Key", key)
		}
		return req, err
	}, true, into)
}

// call sends a request and decodes the JSON answer. It tries again when Datalab is busy, and,
// for a request that is safe to repeat, when the server or the network fails. A file is not sent
// twice after a failure of unknown outcome, since each job is charged.
func (o *ocrPkg) call(ctx context.Context, build func() (*http.Request, error), repeatable bool, into any) error {
	for attempt := 1; ; attempt++ {
		req, err := build()
		if err != nil {
			return err
		}
		status, body, retryAfter, err := o.send(req)
		if err == nil && status >= 200 && status < 300 {
			if err := json.Unmarshal(body, into); err != nil {
				return fmt.Errorf("datalab sent an answer that is not JSON: %w", err)
			}
			return nil
		}
		if err == nil {
			err = fmt.Errorf("datalab answered %d: %s", status, errorDetail(body))
		}
		busy := status == http.StatusTooManyRequests
		if attempt == maxAttempts || errors.Is(err, ErrDatalabTooLarge) || (!busy && (!repeatable || (status > 0 && status < 500))) {
			return err
		}
		if err := sleep(ctx, max(retryAfter, time.Duration(attempt)*o.PollEvery)); err != nil {
			return err
		}
	}
}

func (o *ocrPkg) send(req *http.Request) (status int, body []byte, retryAfter time.Duration, err error) {
	res, err := o.HTTPClient.Do(req)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("call datalab: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err = io.ReadAll(io.LimitReader(res.Body, maxDatalabResponse+1))
	if err != nil {
		return 0, nil, 0, fmt.Errorf("read datalab answer: %w", err)
	}
	if len(body) > maxDatalabResponse {
		return res.StatusCode, nil, 0, ErrDatalabTooLarge
	}
	if seconds, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && seconds > 0 {
		retryAfter = time.Duration(min(seconds, 60)) * time.Second
	}
	return res.StatusCode, body, retryAfter, nil
}

func errorDetail(body []byte) string {
	var e struct {
		Detail any    `json:"detail"`
		Error  string `json:"error"`
	}
	text := string(body)
	if json.Unmarshal(body, &e) == nil {
		switch {
		case e.Error != "":
			text = e.Error
		case e.Detail != nil:
			text = fmt.Sprint(e.Detail)
		}
	}
	return text[:min(len(text), maxErrorText)]
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
