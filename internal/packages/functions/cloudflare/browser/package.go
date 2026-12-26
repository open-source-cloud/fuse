// Package browser opens pages in Cloudflare Browser Run, a browser that Cloudflare hosts, over its
// HTTP API. The engine needs no browser and no worker for it. The browser worker (ADR-0025) stays
// the way to run a browser of your own.
package browser

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the Cloudflare Browser Run package
const PackageID = "fuse/pkg/cloudflare/browser"

// Function ids
const (
	RunFunctionID               = "run"
	ScriptFunctionID            = "script"
	ContentFunctionID           = "content"
	MarkdownFunctionID          = "markdown"
	LinksFunctionID             = "links"
	ScrapeFunctionID            = "scrape"
	AccessibilityTreeFunctionID = "accessibility-tree"
	JSONFunctionID              = "json"
	SnapshotFunctionID          = "snapshot"
	ScreenshotFunctionID        = "screenshot"
	PDFFunctionID               = "pdf"
	CrawlStartFunctionID        = "crawl-start"
	CrawlGetFunctionID          = "crawl-get"
	CrawlCancelFunctionID       = "crawl-cancel"
)

// defaultTimeout leaves room for a script of two minutes, the longest Cloudflare allows.
const defaultTimeout = 150 * time.Second

// Options configure the package. Every field may be left empty.
type Options struct {
	// Timeout bounds one call. Zero means two and a half minutes.
	Timeout time.Duration
	// Endpoint replaces the address of the Cloudflare API in tests.
	Endpoint string
}

type browserPkg struct {
	files *files.Store
	http  *http.Client
	opts  Options
}

func param(name, typ, description string) workflow.ParameterSchema {
	return cloud.Param(name, typ, description, nil)
}

func required(name, typ, description string) workflow.ParameterSchema {
	p := param(name, typ, description)
	p.Required = true
	return p
}

// New creates the Cloudflare Browser Run package. store may be nil, then only inline results work.
func New(store *files.Store, opts Options) *workflow.Package {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.Endpoint == "" {
		opts.Endpoint = defaultEndpoint
	}
	opts.Endpoint = strings.TrimSuffix(opts.Endpoint, "/")
	if store == nil {
		store = files.New(nil)
	}
	p := &browserPkg{files: store, opts: opts, http: &http.Client{
		// The API does not redirect. Following one could take the page's data to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	functions := append(p.scriptFunctions(), p.readFunctions()...)
	functions = append(functions, p.fileFunctions()...)
	return workflow.NewPackage(PackageID, append(functions, p.crawlFunctions()...)...)
}

func (p *browserPkg) scriptFunctions() []*workflow.PackagedFunction {
	return []*workflow.PackagedFunction{
		workflow.NewFunction(RunFunctionID, metadata([]workflow.ParameterSchema{
			required("steps", "[]any", "Steps to run in order, the same as in the browser worker: {action, url, selector, value, key, fields, fullPage, name}. Actions: goto, click, fill, press, waitFor, text, html, extract, screenshot. The first is goto"),
			param("userAgent", "string", "User agent of the browser"),
			param("viewport", "map[string]any", "Page size: {width, height}"),
			param("stepTimeout", "int", "Milliseconds each step may wait for the page (default 30000)"),
			param("timeout", "int", "Milliseconds for all the steps, at most 120000 (default 60000)"),
		}, jsonOutput(
			param("url", "string", "Address of the page after the last step"),
			param("title", "string", "Title of the page after the last step"),
			param("results", "map[string]any", "Results of the steps that read the page, by step name or action"),
		)), p.run(runSteps)),
		workflow.NewFunction(ScriptFunctionID, metadata([]workflow.ParameterSchema{
			required("code", "string", "Playwright code: async ({ page, context, browser }) => { ... }. What it returns is the result"),
			param("timeout", "int", "Milliseconds for the script, at most 120000 (default 60000)"),
		}, jsonOutput(
			param("result", "any", "What the script returned"),
			param("contentBase64", "string", "What the script returned, as base64, when it returned bytes"),
			param("contentType", "string", "Content type, when the script returned bytes"),
		)), p.run(script)),
	}
}

func (p *browserPkg) readFunctions() []*workflow.PackagedFunction {
	count := param("count", "int", "Number of items")
	return []*workflow.PackagedFunction{
		workflow.NewFunction(ContentFunctionID, pageMetadata(nil,
			jsonOutput(param("html", "string", "HTML of the page after its scripts ran"))), p.run(content)),
		workflow.NewFunction(MarkdownFunctionID, pageMetadata(nil,
			jsonOutput(param("markdown", "string", "The page as Markdown"))), p.run(markdown)),
		workflow.NewFunction(LinksFunctionID, pageMetadata([]workflow.ParameterSchema{
			param("visibleOnly", "bool", "Only links a person can see (default false)"),
			param("excludeExternal", "bool", "Leave out links to other sites (default false)"),
		}, jsonOutput(param("links", "[]any", "Addresses of the links"), count)), p.run(links)),
		workflow.NewFunction(ScrapeFunctionID, pageMetadata([]workflow.ParameterSchema{
			required("selectors", "[]any", "CSS selectors of the elements to read"),
		}, jsonOutput(param("elements", "[]any", "One item for each selector: {selector, results} with text, html, attributes, position and size"), count)), p.run(scrape)),
		workflow.NewFunction(AccessibilityTreeFunctionID, pageMetadata(nil,
			jsonOutput(param("tree", "map[string]any", "Accessibility tree of the page: role, name, children"))), p.run(accessibilityTree)),
		workflow.NewFunction(JSONFunctionID, pageMetadata([]workflow.ParameterSchema{
			param("prompt", "string", "What to read from the page"),
			param("schema", "map[string]any", "JSON Schema of the data to return"),
			param("model", "string", "Model to use, as provider/model (default a Workers AI model, charged by Cloudflare)"),
			param("modelKey", "string", "API key of the model's provider. Map it from a credential"),
		}, jsonOutput(param("data", "any", "Data a model read from the page"))), p.run(extractJSON)),
		workflow.NewFunction(SnapshotFunctionID, pageMetadata([]workflow.ParameterSchema{
			param("formats", "[]any", "What to return from one visit: content, screenshot, markdown, accessibilityTree, pdf, links, scrape, json (default content and screenshot)"),
		}, jsonOutput(param("snapshot", "map[string]any", "One field for each format. Files are base64"))), p.run(snapshot)),
	}
}

func (p *browserPkg) fileFunctions() []*workflow.PackagedFunction {
	output := []workflow.ParameterSchema{
		param("file", "string", "Object store key the file was saved to"),
		param("contentBase64", "string", "The file as base64, when no file key was given"),
		param("contentType", "string", "Content type"),
		param("size", "int", "Size in bytes"),
	}
	return []*workflow.PackagedFunction{
		workflow.NewFunction(ScreenshotFunctionID, pageMetadata([]workflow.ParameterSchema{
			param("fullPage", "bool", "The whole page instead of the visible part (default false)"),
			param("selector", "string", "Only this element"),
			param("type", "string", "png, jpeg or webp (default png)").OneOf("png", "jpeg", "webp"),
			param("quality", "int", "0 to 100, for jpeg and webp"),
		}, output), p.run(screenshot)),
		workflow.NewFunction(PDFFunctionID, pageMetadata([]workflow.ParameterSchema{
			param("format", "string", "Paper size: a4, letter, legal and others (default letter)"),
			param("landscape", "bool", "Landscape pages (default false)"),
			param("printBackground", "bool", "Print background colors and images"),
			param("margin", "map[string]any", "Margins: {top, right, bottom, left}, such as 1cm"),
		}, output), p.run(pdf)),
	}
}

func (p *browserPkg) crawlFunctions() []*workflow.PackagedFunction {
	job := required("jobId", "string", "Id of the crawl, from crawl-start")
	return []*workflow.PackagedFunction{
		workflow.NewFunction(CrawlStartFunctionID, metadata([]workflow.ParameterSchema{
			required("url", "string", "Address to start from"),
			param("limit", "int", "Most pages to visit (default 10)"),
			param("depth", "int", "How many links away from the first page to go"),
			param("formats", "[]any", "html, markdown or json (default html)"),
			param("render", "bool", "False reads pages without a browser"),
			param("source", "string", "Where pages come from: all, sitemaps or links (default all)").OneOf("all", "sitemaps", "links"),
			optionsParam,
		}, []workflow.ParameterSchema{param("jobId", "string", "Id of the crawl, for crawl-get")}), p.run(crawlStart)),
		workflow.NewFunction(CrawlGetFunctionID, metadata([]workflow.ParameterSchema{
			job,
			param("limit", "int", "Most pages to return"),
			param("cursor", "string", "Where to go on from, from the last call"),
			param("status", "string", "Only pages with this status, such as completed"),
		}, jsonOutput(
			param("status", "string", "running, completed, errored or cancelled_*"),
			param("running", "bool", "True while the crawl is not finished"),
			param("records", "[]any", "Pages: url, status, html, markdown, json, metadata"),
			param("count", "int", "Number of pages returned"),
			param("cursor", "string", "Set when there are more pages to get"),
			param("total", "int", "Pages found"),
			param("finished", "int", "Pages done"),
			param("browserSecondsUsed", "float64", "Browser time the crawl used"),
		)), p.run(crawlGet)),
		workflow.NewFunction(CrawlCancelFunctionID, metadata([]workflow.ParameterSchema{job},
			[]workflow.ParameterSchema{param("cancelled", "bool", "True when the crawl was cancelled")}), p.run(crawlCancel)),
	}
}

var optionsParam = param("options", "map[string]any", "Any other field of the Cloudflare API for this call")

func jsonOutput(output ...workflow.ParameterSchema) []workflow.ParameterSchema {
	return append(output,
		param("file", "string", "Object store key the result was saved to, instead of being returned"),
		param("size", "int", "Size of the result in bytes"),
	)
}

func pageMetadata(params, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	page := []workflow.ParameterSchema{
		param("url", "string", "Address of the page"),
		param("html", "string", "HTML to open instead of an address"),
	}
	return metadata(slices.Concat(page, params, []workflow.ParameterSchema{
		param("waitUntil", "string", "When the page counts as open: load, domcontentloaded, networkidle0 or networkidle2 (default domcontentloaded)").OneOf("load", "domcontentloaded", "networkidle0", "networkidle2"),
		param("waitForSelector", "string", "Wait until this CSS selector is on the page"),
		param("waitForTimeout", "int", "Milliseconds to wait after the page opened"),
		param("timeout", "int", "Milliseconds the page may take to open"),
		param("userAgent", "string", "User agent of the browser"),
		param("viewport", "map[string]any", "Page size: {width, height}"),
		param("headers", "map[string]any", "Extra HTTP headers for the page's requests"),
		param("cookies", "[]any", "Cookies to set: {name, value, domain or url}"),
		param("username", "string", "User for HTTP basic authentication on the page"),
		param("password", "string", "Password for HTTP basic authentication. Map it from a credential"),
		param("cacheTtl", "int", "Seconds Cloudflare may answer from its cache (default 5, 0 turns it off)"),
		optionsParam,
	}), output)
}

func metadata(params, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	for _, out := range output {
		if out.Name == "file" {
			params = append(params, param("file", "string", "Object store key to save the result to. When empty it is returned inline (up to 1 MiB)"))
		}
	}
	return cloud.Metadata(append(params,
		required("accountId", "string", "Cloudflare account id. Map it from a credential"),
		required("apiToken", "string", "API token with the permission Browser Rendering - Edit. Map it from a credential"),
	), output)
}
