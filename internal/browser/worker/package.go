package worker

import (
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id the browser worker registers its functions under.
const PackageID = "browser/playwright"

// Function ids.
const (
	FunctionRun      = "run"
	FunctionPageText = "page_text"
)

// Package returns the package the worker registers with the engine, pointing at endpoint.
func Package(endpoint string) *workflow.Package {
	pkg := workflow.NewPackage(PackageID,
		&workflow.PackagedFunction{ID: FunctionRun, Metadata: runMetadata()},
		&workflow.PackagedFunction{ID: FunctionPageText, Metadata: pageTextMetadata()},
	)
	pkg.Endpoint = endpoint
	return pkg
}

func runMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: pkgtransport.HTTP,
		Input: workflow.InputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "steps", Type: "[]any", Required: true, Description: "Steps run in one browser session, in order. The first is goto. " +
					"Each step is {action, ...}: goto {url}, click {selector}, fill {selector, value}, press {selector, key}, waitFor {selector}, " +
					"text {selector?}, html {selector?}, extract {selector? (rows, CSS), fields: {name: \"css\" or \"css@attribute\"}}, screenshot {fullPage?, file? (object store key to save it to)}. " +
					"Reading steps store their value under name (default: the action)."},
				{Name: "userAgent", Type: "string", Required: false, Description: "User agent of the session"},
				{Name: "viewport", Type: "map", Required: false, Description: "Viewport {width, height}"},
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "url", Type: "string", Description: "URL after the last step"},
				{Name: "title", Type: "string", Description: "Page title after the last step"},
				{Name: "results", Type: "map", Description: "Values of the reading steps by name; a screenshot is {file, contentType, size} when the step has a file, else a base64 PNG"},
			},
		},
	}
}

func pageTextMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: pkgtransport.HTTP,
		Input: workflow.InputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "url", Type: "string", Required: true, Description: "Page to open (http or https)"},
				{Name: "selector", Type: "string", Required: false, Description: "Only the text of this element (CSS or Playwright selector)"},
				{Name: "maxChars", Type: "int", Required: false, Default: defaultMaxChars, Description: "Cut the text after this many characters"},
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "url", Type: "string", Description: "Final URL after redirects"},
				{Name: "title", Type: "string", Description: "Page title"},
				{Name: "text", Type: "string", Description: "Visible text of the page or element"},
				{Name: "truncated", Type: "bool", Description: "True when the text was cut at maxChars"},
			},
		},
	}
}
