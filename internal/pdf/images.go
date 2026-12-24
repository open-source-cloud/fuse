package pdf

import (
	"fmt"
	"math"

	"github.com/klippa-app/go-pdfium/enums"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
)

const (
	// minImageShare is the part of a page that images must cover for the page to count as having
	// one. It leaves out logos, seals and signatures.
	minImageShare = 0.05
	// maxFormDepth bounds the forms inside forms that are searched for images.
	maxFormDepth = 4
)

// HasLargeImage reports whether images cover a good part of a page (0 based). Text inside them is
// not in the text of the page.
func (d *Document) HasLargeImage(index int) (bool, error) {
	if err := d.turnTo(index); err != nil {
		return false, err
	}
	size, err := d.session.instance.GetPageSize(&requests.GetPageSize{Page: d.page(index)})
	if err != nil {
		return false, fmt.Errorf("read page %d: %w", index+1, err)
	}
	objects, err := d.session.instance.FPDFPage_CountObjects(&requests.FPDFPage_CountObjects{Page: d.page(index)})
	if err != nil {
		return false, fmt.Errorf("read page %d: %w", index+1, err)
	}
	covered, wanted := 0.0, minImageShare*size.Width*size.Height
	for i := 0; i < objects.Count && covered < wanted; i++ {
		obj, err := d.session.instance.FPDFPage_GetObject(&requests.FPDFPage_GetObject{Page: d.page(index), Index: i})
		if err == nil {
			covered += d.imageArea(obj.PageObject, 0)
		}
	}
	return wanted > 0 && covered >= wanted, nil
}

// imageArea is the area of an image, or of the images in a form, in square points.
func (d *Document) imageArea(obj references.FPDF_PAGEOBJECT, depth int) float64 {
	kind, err := d.session.instance.FPDFPageObj_GetType(&requests.FPDFPageObj_GetType{PageObject: obj})
	if err != nil {
		return 0
	}
	switch {
	case kind.Type == enums.FPDF_PAGEOBJ_IMAGE:
		box, err := d.session.instance.FPDFPageObj_GetBounds(&requests.FPDFPageObj_GetBounds{PageObject: obj})
		if err != nil {
			return 0
		}
		return max(0, float64(box.Right-box.Left)) * max(0, float64(box.Top-box.Bottom))
	case kind.Type == enums.FPDF_PAGEOBJ_FORM && depth < maxFormDepth:
		return d.formImageArea(obj, depth)
	}
	return 0
}

// formImageArea adds up the images of a form. They are measured in the form's own units, which
// its matrix turns into those of the page.
func (d *Document) formImageArea(form references.FPDF_PAGEOBJECT, depth int) float64 {
	count, err := d.session.instance.FPDFFormObj_CountObjects(&requests.FPDFFormObj_CountObjects{PageObject: form})
	if err != nil {
		return 0
	}
	res, err := d.session.instance.FPDFPageObj_GetMatrix(&requests.FPDFPageObj_GetMatrix{PageObject: form})
	if err != nil {
		return 0
	}
	area := 0.0
	for i := range count.Count {
		child, err := d.session.instance.FPDFFormObj_GetObject(&requests.FPDFFormObj_GetObject{PageObject: form, Index: uint64(i)}) //nolint:gosec // G115: not negative
		if err == nil {
			area += d.imageArea(child.PageObject, depth+1)
		}
	}
	m := res.Matrix
	return area * math.Abs(float64(m.A)*float64(m.D)-float64(m.B)*float64(m.C))
}
