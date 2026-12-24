package browser

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
)

var (
	// ErrPageRequired is returned when a node has neither a url nor html
	ErrPageRequired = errors.New("set url or html, and only one of them")
	// ErrBadURL is returned for an address that is not http or https
	ErrBadURL = errors.New("url must be an http or https address")
	// ErrBadNumber is returned for an input that must be a number of zero or more
	ErrBadNumber = errors.New("must be a number, zero or more")
)

func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ErrBadURL
	}
	return nil
}

// request builds the body of a page call. It starts from the options input, which takes any field
// of the Cloudflare API, and the named inputs win over it.
func (c *call) request() (map[string]any, error) {
	options, err := c.input.GetObject("options")
	if err != nil {
		return nil, err
	}
	body := maps.Clone(options)
	if body == nil {
		body = map[string]any{}
	}
	return body, nil
}

// pageRequest is request with the page to open and how to open it.
func (c *call) pageRequest() (map[string]any, error) {
	body, err := c.request()
	if err != nil {
		return nil, err
	}
	address, html := c.input.GetStr("url"), c.input.GetStr("html")
	if (address == "") == (html == "") {
		return nil, ErrPageRequired
	}
	if html != "" {
		body["html"] = html
	} else {
		if err := checkURL(address); err != nil {
			return nil, err
		}
		body["url"] = address
	}
	if selector := c.input.GetStr("waitForSelector"); selector != "" {
		if err := merge(body, "waitForSelector", "selector", selector); err != nil {
			return nil, err
		}
	}
	if wait := c.input.GetStr("waitUntil"); wait != "" {
		if err := merge(body, "gotoOptions", "waitUntil", wait); err != nil {
			return nil, err
		}
	}
	if err := c.addNumbers(body); err != nil {
		return nil, err
	}
	return body, c.addIdentity(body)
}

func (c *call) addNumbers(body map[string]any) error {
	wait, ok, err := c.number("waitForTimeout")
	if err != nil {
		return err
	}
	if ok {
		body["waitForTimeout"] = wait
	}
	timeout, ok, err := c.number("timeout")
	if err != nil || !ok {
		return err
	}
	return merge(body, "gotoOptions", "timeout", timeout)
}

// addIdentity sets what the page sees of the browser: headers, cookies, sign-in and size.
func (c *call) addIdentity(body map[string]any) error {
	if agent := c.input.GetStr("userAgent"); agent != "" {
		body["userAgent"] = agent
	}
	for input, field := range map[string]string{"viewport": "viewport", "headers": "setExtraHTTPHeaders"} {
		value, err := c.input.GetObject(input)
		if err != nil {
			return err
		}
		if len(value) > 0 {
			body[field] = value
		}
	}
	if cookies := c.input.GetAnySliceOrDefault("cookies", nil); len(cookies) > 0 {
		body["cookies"] = cookies
	}
	if user := c.input.GetStr("username"); user != "" {
		body["authenticate"] = map[string]any{"username": user, "password": c.input.GetStr("password")}
	}
	return nil
}

// merge sets one field of an object in body and keeps its other fields.
func merge(body map[string]any, object, field string, value any) error {
	fields := map[string]any{}
	if current, ok := body[object]; ok {
		m, isMap := current.(map[string]any)
		if !isMap {
			return fmt.Errorf("options.%s must be an object", object)
		}
		fields = maps.Clone(m)
	}
	fields[field] = value
	body[object] = fields
	return nil
}

// number reads a whole number input. ok is false when it is not set.
func (c *call) number(name string) (int, bool, error) {
	raw := c.input.Get(name)
	if raw == nil || raw == "" {
		return 0, false, nil
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(raw)), 64)
	if err != nil || n < 0 || n > 1e9 {
		return 0, false, fmt.Errorf("%s %w", name, ErrBadNumber)
	}
	return int(n), true, nil
}

// copyInputs moves the inputs that are set into body, under the API's field names.
func (c *call) copyInputs(body map[string]any, fields map[string]string) {
	for input, field := range fields {
		if value := c.input.Get(input); value != nil && value != "" {
			body[field] = value
		}
	}
}

// query holds how long Cloudflare may answer from its cache.
func (c *call) query() (url.Values, error) {
	ttl, ok, err := c.number("cacheTtl")
	if err != nil || !ok {
		return nil, err
	}
	return url.Values{"cacheTTL": {strconv.Itoa(ttl)}}, nil
}

// page sends a page call. prepare adds the fields of one function, and may be nil.
func (c *call) page(path string, prepare func(body map[string]any) error) (*answer, error) {
	body, err := c.pageRequest()
	if err != nil {
		return nil, err
	}
	if prepare != nil {
		if err := prepare(body); err != nil {
			return nil, err
		}
	}
	query, err := c.query()
	if err != nil {
		return nil, err
	}
	return c.post(path, query, body)
}

// value is a page call that answers with JSON.
func (c *call) value(path, output string, prepare func(body map[string]any) error) (map[string]any, error) {
	a, err := c.page(path, prepare)
	if err != nil {
		return nil, err
	}
	value, err := c.result(a)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if list, ok := value.([]any); ok {
		out["count"] = len(list)
	}
	return out, c.putValue(output, value, out)
}

// binary is a page call that answers with a file.
func (c *call) binary(path string, prepare func(body map[string]any) error) (map[string]any, error) {
	a, err := c.page(path, prepare)
	if err != nil {
		return nil, err
	}
	if a.contentType == "application/json" {
		if _, err := c.result(a); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w: JSON instead of a file", ErrCloudflare, ErrBadAnswer)
	}
	out := map[string]any{}
	return out, c.putBinary(a, out)
}

func content(c *call) (map[string]any, error) { return c.value("content", "html", nil) }

func markdown(c *call) (map[string]any, error) { return c.value("markdown", "markdown", nil) }

func links(c *call) (map[string]any, error) {
	return c.value("links", "links", func(body map[string]any) error {
		c.copyInputs(body, map[string]string{"visibleOnly": "visibleLinksOnly", "excludeExternal": "excludeExternalLinks"})
		return nil
	})
}

// ErrSelectorsRequired is returned when scrape has no selectors
var ErrSelectorsRequired = errors.New("selectors is required: a list of CSS selectors")

func scrape(c *call) (map[string]any, error) {
	return c.value("scrape", "elements", func(body map[string]any) error {
		var elements []any
		for _, item := range c.input.GetAnySliceOrDefault("selectors", nil) {
			selector, ok := item.(string)
			if !ok || selector == "" {
				return ErrSelectorsRequired
			}
			elements = append(elements, map[string]any{"selector": selector})
		}
		if len(elements) == 0 {
			return ErrSelectorsRequired
		}
		body["elements"] = elements
		return nil
	})
}

func accessibilityTree(c *call) (map[string]any, error) {
	return c.value("accessibilityTree", "tree", nil)
}

// ErrPromptRequired is returned when json has neither a prompt nor a schema
var ErrPromptRequired = errors.New("prompt or schema is required")

func extractJSON(c *call) (map[string]any, error) {
	return c.value("json", "data", func(body map[string]any) error {
		schema, err := c.input.GetObject("schema")
		if err != nil {
			return err
		}
		prompt := c.input.GetStr("prompt")
		if prompt == "" && len(schema) == 0 {
			return ErrPromptRequired
		}
		if prompt != "" {
			body["prompt"] = prompt
		}
		if len(schema) > 0 {
			body["response_format"] = map[string]any{"type": "json_schema", "json_schema": schema}
		}
		if model := c.input.GetStr("model"); model != "" {
			body["custom_ai"] = []any{map[string]any{"model": model, "authorization": bearer(c.input.GetStr("modelKey"))}}
		}
		return nil
	})
}

// bearer writes a model key the way the API takes it.
func bearer(key string) string {
	if strings.HasPrefix(key, "Bearer ") {
		return key
	}
	return "Bearer " + key
}

func snapshot(c *call) (map[string]any, error) {
	return c.value("snapshot", "snapshot", func(body map[string]any) error {
		c.copyInputs(body, map[string]string{"formats": "formats"})
		return nil
	})
}

func screenshot(c *call) (map[string]any, error) {
	return c.binary("screenshot", func(body map[string]any) error {
		c.copyInputs(body, map[string]string{"selector": "selector"})
		for input, field := range map[string]string{"fullPage": "fullPage", "type": "type", "quality": "quality"} {
			if value := c.input.Get(input); value != nil && value != "" {
				if err := merge(body, "screenshotOptions", field, value); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func pdf(c *call) (map[string]any, error) {
	return c.binary("pdf", func(body map[string]any) error {
		fields := map[string]string{
			"format": "format", "landscape": "landscape", "printBackground": "printBackground", "margin": "margin",
		}
		for input, field := range fields {
			if value := c.input.Get(input); value != nil && value != "" {
				if err := merge(body, "pdfOptions", field, value); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
