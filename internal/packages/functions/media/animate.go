package media

import (
	"context"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// pageSide is the shorter side of every page in CSS pixels. A larger video is the same page with more dots.
	pageSide    = 1080
	maxPageFile = 32 << 20
	maxBlur     = 16
	motionFile  = "motion.mp4"
	templateDir = "motion/"
)

var (
	errTemplate   = errors.New("there is no such template")
	errPageLength = errors.New("duration is required: the page did not set fuse.duration")
	errPageFile   = fmt.Errorf("is larger than %d MB, which is the limit for a file of a page", maxPageFile>>20)
	errFileName   = errors.New("must be a name with letters, numbers, dots, dashes and underscores")
	errBothPages  = errors.New("give html or template, not both")
)

//go:embed motion/*.html
var templates embed.FS

var templateNames = []string{"reel"}

func animateMetadata() workflow.FunctionMetadata {
	return pdf.Metadata([]workflow.ParameterSchema{
		required("output", "string", "Key to write the video to. It ends with .mp4"),
		pdf.Param("template", "string", "A ready animation: "+strings.Join(templateNames, ", ")+" (default reel). Its texts and scenes go in data", nil).OneOf(templateNames...),
		pdf.Param("html", "string", "A page of your own instead of the template: its HTML, or the key of an .html file. It animates with CSS or JavaScript, and reads window.fuse. Google Fonts work by their usual address", nil),
		pdf.Param("data", "map", "What the page shows. It is window.fuse.data", nil),
		pdf.Param("files", "map", "Files the page may use, as name and key, such as {\"photo.jpg\": \"shorts/photo.jpg\"}. The page finds them at files/<name>. Besides Google Fonts, it reaches nothing else", nil),
		pdf.Param("duration", "float64", "Seconds. Required for a page that does not set fuse.duration", nil),
		pdf.Param("aspect", "string", "Shape: 9:16 (default), 16:9, 1:1 or 4:5. The shorter side of the page has 1080 CSS pixels", "9:16").OneOf(shapeNames...),
		pdf.Param("resolution", "int", "Pixels of the shorter side of the video, 240 to 2160 (default 1080)", 1080),
		pdf.Param("fps", "int", "Frames per second, 10 to 60 (default 30)", defaultFPS),
		pdf.Param("blur", "int", "Pictures in each frame, 1 to 16 (default 1). With 4 or more, fast movement gets the blur of a camera, and the work takes as many times longer. The templates have it already", 1),
	}, []workflow.ParameterSchema{
		pdf.Param("file", "string", "Key the video was written to", nil),
		pdf.Param("duration", "float64", "Seconds", nil),
		pdf.Param("width", "int", "Width in pixels", nil),
		pdf.Param("height", "int", "Height in pixels", nil),
		pdf.Param("size", "int", "Size in bytes", nil),
	})
}

// motion is one animated page on its way to become a video.
type motion struct {
	*job
	spec                pageSpec
	width, height       int
	fps, blur           int
	frames              int
	seconds, maxSeconds float64
}

// animate turns a page into a video without sound, one frame at a time.
func animate(ctx context.Context, j *job, input *workflow.FunctionInput) (map[string]any, error) {
	key, _, err := outputInput(input, ".mp4")
	if err != nil {
		return nil, err
	}
	m := &motion{job: j, maxSeconds: j.MaxDuration.Seconds()}
	if err := m.read(ctx, input); err != nil {
		return nil, err
	}
	if err := m.film(ctx); err != nil {
		return nil, err
	}
	out, err := j.save(ctx, motionFile, key)
	if err != nil {
		return nil, err
	}
	out["duration"], out["width"], out["height"] = round(float64(m.frames)/float64(m.fps)), m.width, m.height
	return out, nil
}

func (m *motion) read(ctx context.Context, input *workflow.FunctionInput) error {
	f, err := frameInput(input)
	if err != nil {
		return err
	}
	m.width, m.height, m.fps = f.width, f.height, f.fps
	blur, err := optional(input, "blur", 1, 1, maxBlur)
	if err != nil {
		return err
	}
	m.blur = int(blur)
	if m.seconds, err = optional(input, "duration", 0, 0.1, m.maxSeconds); err != nil {
		return err
	}
	shape := shapes[f.aspect]
	m.spec.width, m.spec.height = even(pageSide*shape[0]), even(pageSide*shape[1])
	m.spec.scale = float64(m.width) / float64(m.spec.width)
	m.spec.fonts = newGoogleFonts(m.HTTPClient)
	if err := m.readPage(ctx, input); err != nil {
		return err
	}
	data, err := mapInput(input, "data")
	if err != nil {
		return err
	}
	names := map[string]string{}
	if err := m.readFiles(ctx, input, names); err != nil {
		return err
	}
	m.spec.config = map[string]any{
		"data": data, "files": names,
		"width": m.spec.width, "height": m.spec.height, "fps": m.fps, "duration": m.seconds,
	}
	return nil
}

func (m *motion) readPage(ctx context.Context, input *workflow.FunctionInput) error {
	m.spec.assets = map[string]asset{}
	html, name := strings.TrimSpace(input.GetStr("html")), input.GetStr("template")
	if html != "" {
		if name != "" {
			return errBothPages
		}
		data := []byte(html)
		if !strings.Contains(html, "<") {
			var err error
			if data, err = m.readSmall(ctx, html); err != nil {
				return fmt.Errorf("html: %w", err)
			}
		}
		m.spec.assets[""] = newAsset("page.html", data)
		return nil
	}
	if name == "" {
		name = templateNames[0]
	}
	if !slices.Contains(templateNames, name) {
		return fmt.Errorf("template %q: %w, use %s", name, errTemplate, strings.Join(templateNames, ", "))
	}
	data, err := templates.ReadFile(templateDir + name + ".html")
	if err != nil {
		return err
	}
	m.spec.assets[""] = newAsset("page.html", data)
	return nil
}

var fileName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// readFiles loads the files of the page and fills names with the address of each.
func (m *motion) readFiles(ctx context.Context, input *workflow.FunctionInput, names map[string]string) error {
	files, err := mapInput(input, "files")
	if err != nil {
		return err
	}
	if len(files) > maxScenes {
		return errManyFiles
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !fileName.MatchString(name) {
			return fmt.Errorf("files: %q %w", name, errFileName)
		}
		key, _ := files[name].(string)
		data, err := m.readSmall(ctx, key)
		if err != nil {
			return fmt.Errorf("files: %s: %w", name, err)
		}
		names[name] = "files/" + name
		m.spec.assets[names[name]] = newAsset(key, data)
	}
	return nil
}

// readSmall loads a file that goes to the browser.
func (j *job) readSmall(ctx context.Context, key string) ([]byte, error) {
	if strings.TrimSpace(key) == "" {
		return nil, ErrFileRequired
	}
	body, err := j.Files.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, maxPageFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPageFile {
		return nil, fmt.Errorf("%s %w", key, errPageFile)
	}
	return data, nil
}

// mapInput reads an object, which a small model may write as JSON text.
func mapInput(input *workflow.FunctionInput, key string) (map[string]any, error) {
	out := map[string]any{}
	value := input.Get(key)
	if value == nil || value == "" {
		return out, nil
	}
	if err := decodeList(value, &out); err != nil {
		return nil, fmt.Errorf("%s must be an object: %w", key, err)
	}
	return out, nil
}

func newAsset(name string, data []byte) asset {
	kind := mime.TypeByExtension(path.Ext(name))
	if kind == "" {
		kind = http.DetectContentType(data)
	}
	return asset{contentType: kind, base64: base64.StdEncoding.EncodeToString(data)}
}

// film opens the page in some tabs, each of which draws its share of the frames, and encodes them.
func (m *motion) film(ctx context.Context) error {
	address, token := m.BrowserURL, m.BrowserToken
	if address == "" && m.BrowserPath != "" {
		started, stop, err := m.startBrowser(ctx)
		if err != nil {
			return err
		}
		defer stop()
		address, token = started, ""
	}
	browser, err := dialBrowser(ctx, address, token)
	if err != nil {
		return err
	}
	defer browser.close()
	// A space of its own has no cookies or storage of another page.
	var space struct {
		ID string `json:"browserContextId"`
	}
	if err := browser.call(ctx, "", "Target.createBrowserContext", map[string]any{"disposeOnDetach": true}, &space); err != nil {
		return err
	}
	tabs := make([]*page, m.BrowserTabs)
	defer func() {
		for _, p := range tabs {
			if p != nil {
				p.close()
			}
		}
	}()
	var open errgroup.Group
	for i := range tabs {
		open.Go(func() (err error) {
			tabs[i], err = openPage(ctx, browser, space.ID, m.spec)
			return err
		})
	}
	if err := open.Wait(); err != nil {
		return err
	}
	if err := m.setLength(tabs[0].seconds); err != nil {
		return err
	}
	return m.encode(ctx, tabs)
}

func (m *motion) setLength(page float64) error {
	length := m.seconds
	if length == 0 {
		length = page
	}
	switch {
	case length <= 0:
		return errPageLength
	case length > m.maxSeconds:
		return fmt.Errorf("the video would have %.0f seconds, and the limit is %.0f (MEDIA_MAX_DURATION)", length, m.maxSeconds)
	}
	m.frames = max(int(math.Round(length*float64(m.fps))), 1)
	return nil
}

// encode draws the frames in the tabs and hands them to ffmpeg in order.
func (m *motion) encode(ctx context.Context, tabs []*page) error {
	work, workCtx := errgroup.WithContext(ctx)
	pictures := make([]chan []byte, len(tabs))
	for i, p := range tabs {
		pictures[i] = make(chan []byte, m.blur)
		work.Go(func() error { return m.drawShare(workCtx, p, i, len(tabs), pictures[i]) })
	}
	reader, writer := io.Pipe()
	work.Go(func() error {
		err := m.join(workCtx, pictures, writer)
		_ = writer.CloseWithError(err)
		return err
	})
	work.Go(func() error {
		filters := fmt.Sprintf("scale=%d:%d:in_color_matrix=bt601:in_range=pc:%s,format=yuv420p,setsar=1", m.width, m.height, videoColors)
		if m.blur > 1 {
			filters = fmt.Sprintf("tmix=frames=%d,select='eq(mod(n,%[1]d),%d)',setpts=N/(%d*TB),%s", m.blur, m.blur-1, m.fps, filters)
		}
		err := m.pipeFFmpeg(workCtx, reader, slices.Concat(
			[]string{"-protocol_whitelist", "pipe", "-f", "image2pipe", "-framerate", strconv.Itoa(m.fps * m.blur), "-c:v", "mjpeg", "-threads", "1", "-i", "pipe:0", "-vf", filters},
			m.encodeArgs(m.frames, m.fps, m.width, m.height), []string{motionFile})...)
		_ = reader.CloseWithError(errors.Join(err, io.ErrClosedPipe))
		return err
	})
	return work.Wait()
}

// drawShare draws every nth frame, but goes through the times of all, so that an animation that
// adds up its steps is at the same place in every tab.
func (m *motion) drawShare(ctx context.Context, p *page, share, of int, to chan<- []byte) error {
	var times []float64
	for frame := range m.frames {
		for i := range m.blur {
			// The shutter is open for half of the time between two frames, as in a film camera.
			times = append(times, (float64(frame)+float64(i)/float64(m.blur)/2)/float64(m.fps))
			if frame%of != share {
				continue
			}
			picture, err := p.draw(times)
			if err != nil {
				return err
			}
			times = times[:0]
			select {
			case to <- picture:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

func (m *motion) join(ctx context.Context, from []chan []byte, to io.Writer) error {
	for frame := range m.frames {
		for range m.blur {
			select {
			case picture := <-from[frame%len(from)]:
				if _, err := to.Write(picture); err != nil {
					return err
				}
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}
