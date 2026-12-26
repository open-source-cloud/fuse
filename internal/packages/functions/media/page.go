package media

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// pageAddress is where the browser thinks the page is. The name can never exist, and every
	// request is answered here, so a page reaches no network. Fonts of Google Fonts are the one thing
	// that Fuse gets for it.
	pageAddress = "https://motion.invalid/"
	// pagePolicy closes what requests do not go through: new windows, web sockets and WebRTC.
	pagePolicy = "sandbox allow-scripts allow-same-origin; default-src 'self' data: blob: 'unsafe-inline' 'unsafe-eval'; " +
		"style-src 'self' data: blob: 'unsafe-inline' https://" + fontStyles + "; font-src 'self' data: blob: https://" + fontFiles + "; webrtc 'block'"

	loadTimeout  = time.Minute
	frameTimeout = 30 * time.Second
	closeTimeout = 5 * time.Second
	frameQuality = 95
)

var (
	errTabCrashed = errors.New("the browser ran out of memory or crashed while it drew the page")
	errPageSlow   = fmt.Errorf("the page took more than %s to load, or its script never ends", loadTimeout)
	errFrameSlow  = fmt.Errorf("the page took more than %s to draw one frame", frameTimeout)
)

//go:embed motion/clock.js
var clockScript string

// asset is a file the page may ask for.
type asset struct {
	contentType string
	base64      string
}

// pageSpec is what every tab of one video shows.
type pageSpec struct {
	width, height int // in CSS pixels
	scale         float64
	config        map[string]any   // window.fuse
	assets        map[string]asset // by path, and the page itself is ""
	fonts         *googleFonts
}

// page is one tab of the browser.
type page struct {
	browser *devtools
	target  string
	session string
	assets  map[string]asset
	fonts   *googleFonts
	ctx     context.Context
	fail    context.CancelCauseFunc
	seconds float64 // the length the page asked for, or 0
}

// openPage opens a tab, loads the page and waits until it is ready for its first frame.
func openPage(ctx context.Context, d *devtools, space string, spec pageSpec) (*page, error) {
	p := &page{browser: d, assets: spec.assets, fonts: spec.fonts}
	p.ctx, p.fail = context.WithCancelCause(ctx)
	if err := p.open(space, spec); err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

func (p *page) open(space string, spec pageSpec) error {
	config, err := json.Marshal(spec.config)
	if err != nil {
		return err
	}
	d := p.browser
	var target struct {
		ID string `json:"targetId"`
	}
	// Chrome does not draw a tab that is behind another one, so each has its own window.
	if err := d.call(p.ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": space, "newWindow": true}, &target); err != nil {
		return err
	}
	p.target = target.ID
	var tab struct {
		Session string `json:"sessionId"`
	}
	if err := d.call(p.ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.ID, "flatten": true}, &tab); err != nil {
		return err
	}
	p.session = tab.Session
	d.on(p.session, p.event)
	for _, command := range []struct {
		method string
		params map[string]any
	}{
		{"Runtime.enable", nil},
		{"Page.enable", nil},
		{"Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": "*"}}}},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": spec.width, "height": spec.height, "deviceScaleFactor": spec.scale, "mobile": false}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": strings.TrimSpace(clockScript) + "(" + string(config) + ")"}},
		{"Page.navigate", map[string]any{"url": pageAddress}},
	} {
		if err := d.call(p.ctx, p.session, command.method, command.params, nil); err != nil {
			return err
		}
	}
	return p.evaluate("__fuse.load()", loadTimeout, errPageSlow, &p.seconds)
}

// event handles what the tab tells. It is called by the reader of the connection.
func (p *page) event(method string, params json.RawMessage) {
	switch method {
	case "Fetch.requestPaused":
		var request struct {
			ID      string `json:"requestId"`
			Request struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		if json.Unmarshal(params, &request) == nil {
			go p.answer(request.ID, request.Request.URL)
		}
	case "Runtime.exceptionThrown":
		var thrown struct {
			Details exception `json:"exceptionDetails"`
		}
		if json.Unmarshal(params, &thrown) == nil {
			p.fail(thrown.Details.error())
		}
	case "Inspector.targetCrashed":
		p.fail(errTabCrashed)
	}
}

// answer gives the tab one of the files of the page or a font, and refuses everything else.
func (p *page) answer(id, address string) {
	file, known := p.file(address)
	if !known {
		_, _ = p.browser.send(p.ctx, p.session, "Fetch.failRequest", map[string]any{"requestId": id, "errorReason": "BlockedByClient"})
		return
	}
	_, _ = p.browser.send(p.ctx, p.session, "Fetch.fulfillRequest", map[string]any{
		"requestId": id, "responseCode": 200, "body": file.base64,
		"responseHeaders": []any{
			header("Content-Type", file.contentType),
			header("Content-Security-Policy", pagePolicy),
			header("X-DNS-Prefetch-Control", "off"),
			header("Access-Control-Allow-Origin", "*"),
		},
	})
}

func (p *page) file(address string) (asset, bool) {
	if fromGoogleFonts(address) {
		font, err := p.fonts.get(p.ctx, address, browserAgent)
		if err != nil {
			// The browser would use another font and say nothing.
			p.fail(err)
			return asset{}, false
		}
		return font.asset(), true
	}
	name, ours := strings.CutPrefix(address, pageAddress)
	name, _, _ = strings.Cut(name, "?")
	name, _, _ = strings.Cut(name, "#")
	file, known := p.assets[name]
	return file, ours && known
}

func header(name, value string) map[string]any { return map[string]any{"name": name, "value": value} }

type exception struct {
	Text      string `json:"text"`
	Exception struct {
		Description string `json:"description"`
	} `json:"exception"`
}

func (e exception) error() error {
	text := e.Exception.Description
	if text == "" {
		text = e.Text
	}
	if len(text) > maxErrorText {
		text = strings.ToValidUTF8(text[:maxErrorText], "")
	}
	return fmt.Errorf("the page failed: %s", text)
}

// evaluate runs an expression in the page and waits for its promise.
func (p *page) evaluate(expression string, limit time.Duration, slow error, into any) error {
	ctx, cancel := context.WithTimeoutCause(p.ctx, limit, slow)
	defer cancel()
	var out struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *exception `json:"exceptionDetails"`
	}
	err := p.browser.call(ctx, p.session, "Runtime.evaluate", map[string]any{"expression": expression, "awaitPromise": true, "returnByValue": true}, &out)
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case err != nil:
		return err
	case out.Exception != nil:
		return out.Exception.error()
	case into == nil || out.Result.Value == nil:
		return nil
	}
	return json.Unmarshal(out.Result.Value, into)
}

// draw moves the clock of the page through times, in seconds, and returns a picture of the last.
func (p *page) draw(times []float64) ([]byte, error) {
	list, err := json.Marshal(times)
	if err != nil {
		return nil, err
	}
	if err := p.evaluate("__fuse.seek("+string(list)+")", frameTimeout, errFrameSlow, nil); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeoutCause(p.ctx, frameTimeout, errFrameSlow)
	defer cancel()
	var shot struct {
		Data string `json:"data"`
	}
	err = p.browser.call(ctx, p.session, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": frameQuality, "optimizeForSpeed": true}, &shot)
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(shot.Data)
}

func (p *page) close() {
	p.fail(nil)
	if p.target == "" {
		return
	}
	// The work may have ended because its time is over, and the tab has to close all the same.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), closeTimeout)
	defer cancel()
	_ = p.browser.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": p.target}, nil)
}
