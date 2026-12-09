package render

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/unitedrhino/go-cad/internal/drawing"
)

// PageRenderer prepares layouts from one drawing and shares expanded model
// geometry and font outlines across its pages. Use it from one goroutine.
type PageRenderer struct {
	doc     *drawing.Document
	layouts map[string]*layoutGroup
	prims   map[string][]drawing.Primitive
	opts    RenderOptions
	shaper  *pdfShaper
}

// NewPageRenderer uses Width as the nominal line-weight resolution (default
// 2048), Background as the page color, and FontPath for outlined CAD text.
func NewPageRenderer(doc *drawing.Document, opts RenderOptions) (*PageRenderer, error) {
	if doc == nil {
		return nil, fmt.Errorf("cad: nil drawing")
	}
	opts = normalizeSheetOptions(opts)
	if opts.Width <= 0 {
		opts.Width = 2048
	}
	groups := collectLayoutGroups(doc)
	r := &PageRenderer{doc: doc, layouts: make(map[string]*layoutGroup, len(groups)), prims: make(map[string][]drawing.Primitive), opts: opts, shaper: newPDFShaper(opts.FontPath)}
	for i := range groups {
		r.layouts[groups[i].id] = &groups[i]
	}
	return r, nil
}

func (r *PageRenderer) primitives(group *layoutGroup) []drawing.Primitive {
	if p, ok := r.prims[group.id]; ok {
		return p
	}
	raw := expandLayout(r.doc, group)
	group.bounds, group.hasBounds = layoutContentBounds(raw, group.space)
	p := cleanLayoutPrimitives(raw)
	r.prims[group.id] = p
	return p
}

// Page contains the clipped vector paths of a model sheet or paper layout.
type Page struct {
	viewport drawing.Box2
	width    float64
	stream   []byte // compressed PDF content stream object
	ink      []inkLayer
	warnings []string
}

// Viewport returns the exact native CAD extent [minX,minY,maxX,maxY].
func (p *Page) Viewport() [4]float64 { return boxArray(p.viewport) }

// Warnings reports skipped layout viewports, e.g. unsupported 3-D views.
func (p *Page) Warnings() []string { return append([]string(nil), p.warnings...) }

// Prepare uses the supplied native viewport verbatim. With nil it selects
// the same native extent as RenderLayoutPNG. Paper annotations are drawn
// over the model content from each active paper-space viewport.
func (r *PageRenderer) Prepare(layoutID string, viewport *[4]float64) (*Page, error) {
	group := r.layouts[layoutID]
	if group == nil {
		return nil, fmt.Errorf("cad: unknown layout %q", layoutID)
	}
	if viewport != nil && !validRect(*viewport) {
		return nil, fmt.Errorf("cad: invalid viewport %v", *viewport)
	}
	prims := r.primitives(group)
	var box drawing.Box2
	if viewport == nil {
		var err error
		box, err = layoutRenderViewport(group, nil)
		if err != nil {
			return nil, err
		}
	} else {
		box = arrayBox(*viewport)
	}
	if !validRect(boxArray(box)) {
		return nil, fmt.Errorf("cad: invalid extent for layout %q", layoutID)
	}
	p := &Page{viewport: box, width: float64(r.opts.Width)}
	var content []byte
	k := p.width / (box.MaxX - box.MinX)
	if !finitePositive(k) || !finitePositive((box.MaxY-box.MinY)*k) {
		return nil, fmt.Errorf("cad: unrepresentable page extent for layout %q", layoutID)
	}
	draw := func(prims []drawing.Primitive, clip drawing.Box2) {
		em := newPDFEmitter(box, r.opts.Width, r.opts, r.shaper, r.doc)
		em.k, em.offX, em.offY = k, box.MinX, box.MinY
		em.strokeW = 1.5
		layer := inkLayer{clip: clip, radius: em.strokeW / (2 * k), background: pdfColorOf(r.opts.Background)}
		em.ink = &layer
		for i := range prims {
			em.emit(&prims[i])
		}
		if len(layer.blocks) > 0 {
			p.ink = append(p.ink, layer)
		}
		content = append(content, "q\n"...)
		x, y := em.xy(clip.MinX, clip.MinY)
		content = appendPDFRect(content, x, y, (clip.MaxX-clip.MinX)*k, (clip.MaxY-clip.MinY)*k)
		content = append(content, " W n\n"...)
		content = em.appendPaths(content)
		content = append(content, "Q\n"...)
	}
	bg := pdfEmitter{bg: r.opts.Background, pageW: p.width, pageH: (box.MaxY - box.MinY) * k}
	content = bg.background()
	if group.space == SpacePaper && len(group.viewports) > 0 {
		model := r.primitives(r.layouts["model"])
		for _, vp := range group.viewports {
			clip, ok := intersectBox(arrayBox(vp.Rect), box)
			if !ok {
				continue
			}
			pieces, warnings := composeViewport(model, vp, group.nativePaperSize(), 0.75/k)
			p.warnings = append(p.warnings, warnings...)
			if len(pieces) > 0 {
				draw(pieces, clip)
			}
		}
	}
	draw(prims, box)
	// The first stream of the final page opens the caller's placement transform.
	content = append(content, "Q\n"...)
	p.stream = pdfStream(content)
	return p, nil
}

// PDFPage places a prepared page on a Width by Height MediaBox in points.
// Rect is [left,top,right,bottom] in points from the top left. Geometry is
// uniformly scaled to the rectangle's width, top aligned and clipped to it.
type PDFPage struct {
	Page          *Page
	Width, Height float64
	Rect          [4]float64
}

func (p PDFPage) valid() bool {
	return p.Page != nil && len(p.Page.stream) > 0 && validRect([4]float64{0, 0, p.Width, p.Height}) && validRect(p.Rect) && finitePositive(p.scale())
}

func (p PDFPage) scale() float64 {
	return (p.Rect[2] - p.Rect[0]) / (p.Page.viewport.MaxX - p.Page.viewport.MinX)
}

// point maps the native point into top-left PDF coordinates. Both citation
// projection and the PDF content matrix use this exact affine transform.
func (p PDFPage) point(x, y float64) (float64, float64) {
	v, k := p.Page.viewport, p.scale()
	return p.Rect[0] + (x-v.MinX)*k, p.Rect[1] + (v.MaxY-y)*k
}

// Project clips a native bounding box to visible page space and returns its
// [left,top,right,bottom] extent in points from the top left of the MediaBox.
func (p PDFPage) Project(box [4]float64) ([4]float64, bool) {
	if !p.valid() || !validRect(box) {
		return [4]float64{}, false
	}
	v := p.Page.viewport
	b, ok := intersectBox(v, arrayBox(box))
	if !ok {
		return [4]float64{}, false
	}
	var result drawing.Box2
	result.MinX, result.MinY = p.point(b.MinX, b.MaxY)
	result.MaxX, result.MaxY = p.point(b.MaxX, b.MinY)
	clip, ok := intersectBox(arrayBox(p.Rect), drawing.Box2{MaxX: p.Width, MaxY: p.Height})
	if !ok {
		return [4]float64{}, false
	}
	result, ok = intersectBox(result, clip)
	return boxArray(result), ok
}

func appendPreciseNum(b []byte, n float64) []byte {
	return strconv.AppendFloat(append(b, ' '), n, 'f', -1, 64)
}

func appendPDFRect(b []byte, x, y, w, h float64) []byte {
	for _, v := range [4]float64{x, y, w, h} {
		b = appendPreciseNum(b, v)
	}
	return append(b, " re"...)
}

// RenderPagesPDF writes exactly the selected pages in caller order, including
// blank or repeated pages. Each placement uses the transform used by Project.
func RenderPagesPDF(pages []PDFPage) ([]byte, error) {
	if len(pages) == 0 {
		return nil, fmt.Errorf("cad: no PDF pages")
	}
	w := &pdfWriter{}
	catalog, tree := w.alloc(), w.alloc()
	kids := make([]string, 0, len(pages))
	for i, p := range pages {
		if !p.valid() {
			return nil, fmt.Errorf("cad: invalid placement for page %d", i+1)
		}
		v, r := p.Page.viewport, p.Rect
		x, y := p.point(v.MinX, v.MinY)
		scale := (r[2] - r[0]) / p.Page.width
		prefix := appendPDFRect([]byte("q\n"), r[0], p.Height-r[3], r[2]-r[0], r[3]-r[1])
		prefix = append(prefix, " W n\n"...)
		for _, n := range [6]float64{scale, 0, 0, scale, x, p.Height - y} {
			prefix = appendPreciseNum(prefix, n)
		}
		prefix = append(prefix, " cm\n"...)
		before := w.addStream(prefix)
		data := w.alloc()
		w.set(data, p.Page.stream)
		page := w.alloc()
		body := []byte("<< /Type /Page /Parent 2 0 R /Resources << >> /MediaBox [0 0")
		body = appendPreciseNum(appendPreciseNum(body, p.Width), p.Height)
		body = fmt.Appendf(body, "] /Contents [%d 0 R %d 0 R] >>", before, data)
		w.set(page, body)
		kids = append(kids, fmt.Sprintf("%d 0 R", page))
	}
	w.set(tree, fmt.Appendf(nil, "<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(kids)))
	w.set(catalog, fmt.Appendf(nil, "<< /Type /Catalog /Pages %d 0 R >>", tree))
	return w.bytes(), nil
}

func finitePositive(n float64) bool { return n > 0 && !math.IsInf(n, 0) }

func validRect(b [4]float64) bool {
	for _, n := range b {
		if math.IsInf(n, 0) || math.IsNaN(n) {
			return false
		}
	}
	return b[2] > b[0] && b[3] > b[1] && !math.IsInf(b[2]-b[0], 0) && !math.IsInf(b[3]-b[1], 0)
}

func arrayBox(b [4]float64) drawing.Box2 {
	return drawing.Box2{MinX: b[0], MinY: b[1], MaxX: b[2], MaxY: b[3]}
}
func boxArray(b drawing.Box2) [4]float64 { return [4]float64{b.MinX, b.MinY, b.MaxX, b.MaxY} }
func intersectBox(a, b drawing.Box2) (drawing.Box2, bool) {
	c := drawing.Box2{MinX: max(a.MinX, b.MinX), MinY: max(a.MinY, b.MinY), MaxX: min(a.MaxX, b.MaxX), MaxY: min(a.MaxY, b.MaxY)}
	if c.MinX >= c.MaxX || c.MinY >= c.MaxY {
		return drawing.Box2{}, false
	}
	return c, true
}
