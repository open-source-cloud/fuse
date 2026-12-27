package media

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	fontStyles  = "fonts.googleapis.com"
	fontFiles   = "fonts.gstatic.com"
	fontTimeout = 20 * time.Second
	// maxFonts and maxFontBytes are for one node. The fonts of some languages come in more than a
	// hundred parts, and a page may never ask for all of them.
	maxFonts     = 500
	maxFontBytes = 64 << 20

	// Google Fonts answers with the format the program can read: WOFF2 for a browser, and TrueType
	// for the rest, which is what FFmpeg needs.
	browserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"
	plainAgent   = "fuse"
)

var (
	errFonts     = errors.New("google fonts did not answer: check the network, or put the font in the object store and use its key")
	errNoFont    = errors.New("google fonts has no such font: check the name at fonts.google.com")
	errManyFonts = fmt.Errorf("the fonts are larger than %d MB or more than %d files", maxFontBytes>>20, maxFonts)
)

// googleFonts gets fonts from Google Fonts for one node. Every tab of a video gets the same answer.
type googleFonts struct {
	client *http.Client

	mu    sync.Mutex
	files map[string]*fontFile
	bytes int
}

type fontFile struct {
	once sync.Once
	kind string
	data []byte
	err  error
}

func newGoogleFonts(client *http.Client) *googleFonts {
	return &googleFonts{client: client, files: map[string]*fontFile{}}
}

// fromGoogleFonts tells if an address is a stylesheet or a font of Google Fonts. Pages reach
// nothing else outside of their files.
func fromGoogleFonts(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != schemeHTTPS || u.User != nil {
		return false
	}
	switch u.Host {
	case fontStyles:
		return u.Path == "/css" || u.Path == "/css2" || u.Path == "/icon"
	case fontFiles:
		return strings.HasPrefix(u.Path, "/s/") || u.Path == "/l/font"
	}
	return false
}

// get returns what is at an address that fromGoogleFonts accepts.
func (g *googleFonts) get(ctx context.Context, address, agent string) (*fontFile, error) {
	g.mu.Lock()
	file, known := g.files[address]
	if !known {
		if len(g.files) >= maxFonts {
			g.mu.Unlock()
			return nil, errManyFonts
		}
		file = &fontFile{}
		g.files[address] = file
	}
	g.mu.Unlock()
	file.once.Do(func() { file.kind, file.data, file.err = g.download(ctx, address, agent) })
	return file, file.err
}

func (g *googleFonts) download(ctx context.Context, address, agent string) (kind string, data []byte, err error) {
	ctx, cancel := context.WithTimeoutCause(ctx, fontTimeout, errFonts)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", nil, err
	}
	request.Header.Set("User-Agent", agent)
	response, err := g.client.Do(request)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errFonts, err)
	}
	defer func() { _ = response.Body.Close() }()
	switch {
	case response.StatusCode == http.StatusBadRequest || response.StatusCode == http.StatusNotFound:
		return "", nil, fmt.Errorf("%w (%s)", errNoFont, address)
	case response.StatusCode != http.StatusOK:
		return "", nil, fmt.Errorf("%w: status %d", errFonts, response.StatusCode)
	}
	data, err = io.ReadAll(io.LimitReader(response.Body, maxFontBytes+1))
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errFonts, err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bytes += len(data); g.bytes > maxFontBytes {
		return "", nil, errManyFonts
	}
	return response.Header.Get("Content-Type"), data, nil
}

// asset is the file as a page gets it.
func (f *fontFile) asset() asset {
	return asset{contentType: f.kind, base64: base64.StdEncoding.EncodeToString(f.data)}
}

var (
	fontName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ]*$`)
	fontFace = regexp.MustCompile(`(?s)@font-face\s*\{[^}]*font-weight:\s*(\d+)[^}]*url\((https://[^)\s]+)\)`)
)

// trueType returns the bold font of a family, or the boldest one it has, as a TrueType file.
func (g *googleFonts) trueType(ctx context.Context, family string) (data []byte, bold bool, err error) {
	styles, err := g.get(ctx, "https://"+fontStyles+"/css?family="+url.QueryEscape(family)+":700,400,300", plainAgent)
	if err != nil {
		return nil, false, err
	}
	weight, address := 0, ""
	for _, face := range fontFace.FindAllStringSubmatch(string(styles.data), -1) {
		if w, _ := strconv.Atoi(face[1]); w > weight {
			weight, address = w, face[2]
		}
	}
	if !fromGoogleFonts(address) {
		return nil, false, errNoFont
	}
	file, err := g.get(ctx, address, plainAgent)
	if err != nil {
		return nil, false, err
	}
	return file.data, weight >= 700, nil
}
