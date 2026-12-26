package media

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"

	"github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const maxSide = 8192

var errNoFrame = errors.New("there is no frame at this time: the video is shorter")

var corners = map[string]string{
	"top-right":    "W-w-%[1]d:%[1]d",
	"top-left":     "%[1]d:%[1]d",
	"bottom-right": "W-w-%[1]d:H-h-%[1]d",
	"bottom-left":  "%[1]d:H-h-%[1]d",
}

var cornerNames = []string{"top-right", "top-left", "bottom-right", "bottom-left"}

// logo is a picture over a corner of a video or an image.
type logo struct {
	src    *source
	corner string
	width  float64 // share of the width of the picture
}

var logoParams = []workflow.ParameterSchema{
	pdf.Param("logo", "string", "Key of an image to put over a corner. A PNG or WebP may have transparent parts", nil),
	pdf.Param("logoPosition", "string", "top-right (default), top-left, bottom-right or bottom-left", "top-right").OneOf(cornerNames...),
	pdf.Param("logoWidth", "float64", "Width of the logo as a percentage of the picture, 1 to 100 (default 15)", 15),
}

// logoInput reads the logo inputs. It returns nil when there is no logo.
func (j *job) logoInput(ctx context.Context, input *workflow.FunctionInput) (*logo, error) {
	key := input.GetStr("logo")
	if key == "" {
		return nil, nil
	}
	corner, err := choice("logoPosition", input.GetStr("logoPosition"), cornerNames)
	if err != nil {
		return nil, err
	}
	width, err := optional(input, "logoWidth", 15, 1, 100)
	if err != nil {
		return nil, err
	}
	src, err := j.fetch(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("logo: %w", err)
	}
	if src.kind != kindImage {
		return nil, errors.New("logo must be an image")
	}
	return &logo{src: src, corner: corner, width: width / 100}, nil
}

// draw puts the logo over the stream called in. The margin is 4% of the shorter side. video says
// that the stream has the colors of a video, and not RGB.
func (l *logo) draw(g *graph, in, out string, width, height int, video bool) {
	pixels, format := "format=rgba", "rgb"
	if video {
		pixels, format = "scale="+videoColors+",format=yuva420p", "yuv420"
	}
	n := g.input(l.src.name)
	g.filter("[%d:v]scale=%d:-1:flags=lanczos,format=rgba,%s[logo]", n, max(int(float64(width)*l.width), 2), pixels)
	place := fmt.Sprintf(corners[l.corner], min(width, height)/25)
	g.filter("[%s][logo]overlay=%s:eof_action=repeat:format=%s[%s]", in, place, format, out)
}

// frameShape is how a picture is put in a frame.
type frameShape struct {
	width, height int
	fit           string
	background    string
}

// stillGraph fits an image in a frame. Transparent parts show the background.
func stillGraph(name string, f frameShape) *graph {
	g := &graph{}
	n := g.input(name)
	in := fmt.Sprintf("[%d:v]", n)
	if f.fit == fitBlur {
		g.filter("%ssplit[near][far]", in)
		g.filter("[far]%s,scale=%d:%d,format=rgba[bg]", blurred(f.width, f.height), f.width, f.height)
		in = "[near]"
	} else {
		g.filter("color=c=0x%s:s=%dx%d,format=rgba[bg]", f.background, f.width, f.height)
	}
	if f.fit == fitCrop {
		g.filter("%sscale=%d:%d:force_original_aspect_ratio=increase:flags=lanczos,crop=%[2]d:%[3]d,format=rgba[fg]", in, f.width, f.height)
	} else {
		g.filter("%sscale=%d:%d:force_original_aspect_ratio=decrease:flags=lanczos,format=rgba[fg]", in, f.width, f.height)
	}
	g.filter("[bg][fg]overlay=(W-w)/2:(H-h)/2:format=rgb[still]")
	return g
}

// blurred makes a soft, darker copy of the picture in the shape of the frame, at a quarter of its
// size. Enlarged, it looks the same as one made at full size, and costs little.
func blurred(width, height int) string {
	w, h := even(float64(width)/4), even(float64(height)/4)
	return fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase,crop=%[1]d:%[2]d,gblur=sigma=10,lutyuv=y=(val-16)*0.7+16:u=(val-128)*0.7+128:v=(val-128)*0.7+128,setsar=1", w, h)
}

// even rounds to the nearest even number, since H.264 has no odd sizes.
func even(n float64) int { return max(int(math.Round(n/2))*2, 2) }

func imageMetadata() workflow.FunctionMetadata {
	return pdf.Metadata(append([]workflow.ParameterSchema{
		required("file", "string", "Key of the image: PNG, JPEG or WebP"),
		required("output", "string", "Key to write to. It ends with .png, .jpg or .webp, which decides the format"),
		pdf.Param("width", "int", "Width in pixels. With only one of width and height, the image keeps its shape", nil),
		pdf.Param("height", "int", "Height in pixels", nil),
		pdf.Param("fit", "string", "With both sides: crop fills the frame and cuts the rest (default), pad shows the whole image over background, blur shows it over a blurred copy", fitCrop).OneOf(fits...),
		pdf.Param("background", "string", "Color behind the image, such as #ffffff (default #000000). Transparent parts show it", defaultBackground),
		pdf.Param("quality", "int", "Of .jpg and .webp, 1 to 100 (default 90)", 90),
	}, logoParams...), []workflow.ParameterSchema{
		pdf.Param("file", "string", "Key the image was written to", nil),
		pdf.Param("width", "int", "Width in pixels", nil),
		pdf.Param("height", "int", "Height in pixels", nil),
		pdf.Param("size", "int", "Size in bytes", nil),
	})
}

func makeImage(ctx context.Context, j *job, input *workflow.FunctionInput) (map[string]any, error) {
	key, ext, err := outputInput(input, ".png", ".jpg", ".jpeg", ".webp")
	if err != nil {
		return nil, err
	}
	quality, err := optional(input, "quality", 90, 1, 100)
	if err != nil {
		return nil, err
	}
	src, err := j.fetch(ctx, input.GetStr("file"))
	if err != nil {
		return nil, err
	}
	if src.kind != kindImage {
		return nil, errors.New("file must be an image: use frame to take one from a video")
	}
	shape, err := imageShape(input, src)
	if err != nil {
		return nil, err
	}
	mark, err := j.logoInput(ctx, input)
	if err != nil {
		return nil, err
	}
	g, out := stillGraph(src.name, shape), "still"
	if mark != nil {
		mark.draw(g, out, "marked", shape.width, shape.height, false)
		out = "marked"
	}
	name := "out" + ext
	options := append([]string{"-frames:v", "1"}, imageCodec(ext, quality)...)
	if err := j.runFFmpeg(ctx, g.command(out, name, options...)...); err != nil {
		return nil, err
	}
	result, err := j.save(ctx, name, key)
	if err != nil {
		return nil, err
	}
	result["width"], result["height"] = shape.width, shape.height
	return result, nil
}

func imageShape(input *workflow.FunctionInput, src *source) (frameShape, error) {
	var shape frameShape
	fit, err := choice("fit", input.GetStr("fit"), fits)
	if err != nil {
		return shape, err
	}
	background, err := colorOf("background", input.GetStr("background"), defaultBackground)
	if err != nil {
		return shape, err
	}
	width, err := optional(input, "width", 0, 0, maxSide)
	if err != nil {
		return shape, err
	}
	height, err := optional(input, "height", 0, 0, maxSide)
	if err != nil {
		return shape, err
	}
	w, h := float64(src.width), float64(src.height)
	switch {
	case width == 0 && height == 0:
		width, height = w, h
	case width == 0:
		width = height * w / h
	case height == 0:
		height = width * h / w
	}
	shape = frameShape{width: max(int(math.Round(width)), 1), height: max(int(math.Round(height)), 1), fit: fit, background: background}
	if shape.width*shape.height > maxImagePixels {
		return shape, ErrTooManyPixels
	}
	return shape, nil
}

// imageCodec returns the options that write an image format.
func imageCodec(ext string, quality float64) []string {
	switch ext {
	case ".png":
		return []string{"-pix_fmt", "rgb24"}
	case ".webp":
		return []string{"-c:v", "libwebp", "-quality", sec(quality)}
	default:
		// JPEG quality goes from 2, the best, to 31.
		return []string{"-pix_fmt", "yuvj444p", "-q:v", sec(2 + (100-quality)*29/99)}
	}
}

func frameMetadata() workflow.FunctionMetadata {
	return pdf.Metadata([]workflow.ParameterSchema{
		required("file", "string", "Key of the video"),
		required("output", "string", "Key to write the image to. It ends with .png, .jpg or .webp, which decides the format"),
		pdf.Param("at", "float64", "Second of the video to take (default 0)", 0),
		pdf.Param("width", "int", "Width in pixels (default the width of the video)", nil),
		pdf.Param("quality", "int", "Of .jpg and .webp, 1 to 100 (default 90)", 90),
	}, []workflow.ParameterSchema{
		pdf.Param("file", "string", "Key the image was written to", nil),
		pdf.Param("width", "int", "Width in pixels", nil),
		pdf.Param("height", "int", "Height in pixels", nil),
		pdf.Param("size", "int", "Size in bytes", nil),
	})
}

func frame(ctx context.Context, j *job, input *workflow.FunctionInput) (map[string]any, error) {
	key, ext, err := outputInput(input, ".png", ".jpg", ".jpeg", ".webp")
	if err != nil {
		return nil, err
	}
	at, err := optional(input, "at", 0, 0, 24*3600)
	if err != nil {
		return nil, err
	}
	quality, err := optional(input, "quality", 90, 1, 100)
	if err != nil {
		return nil, err
	}
	src, err := j.fetch(ctx, input.GetStr("file"))
	if err != nil {
		return nil, err
	}
	if src.kind != kindVideo {
		return nil, errNoPicture
	}
	width, err := optional(input, "width", float64(src.width), 1, maxSide)
	if err != nil {
		return nil, err
	}
	w, h := int(width), max(int(math.Round(width*float64(src.height)/float64(src.width))), 1)
	g := &graph{}
	n := g.input(src.name, "-ss", sec(at))
	// RGB in between, since the colors of a video and of a JPEG are written in different ways.
	g.filter("[%d:v]%sscale=%d:%d:flags=lanczos,format=gbrp,setparams=colorspace=gbr:range=pc,setsar=1[out]", n, src.colors(), w, h)
	name := "out" + ext
	options := append([]string{"-frames:v", "1"}, imageCodec(ext, quality)...)
	if err := j.runFFmpeg(ctx, g.command("out", name, options...)...); err != nil {
		return nil, err
	}
	result, err := j.save(ctx, name, key)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errNoFrame
	}
	if err != nil {
		return nil, err
	}
	result["width"], result["height"] = w, h
	return result, nil
}
