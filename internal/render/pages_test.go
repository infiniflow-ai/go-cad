package render

import (
	"bytes"
	"math"
	"testing"

	"github.com/unitedrhino/go-cad/internal/drawing"
	"github.com/unitedrhino/go-cad/internal/entity"
	"github.com/unitedrhino/go-cad/internal/object"
)

func TestPreparedPagesKeepLayoutClipAndPlacement(t *testing.T) {
	doc := newTestDocument()
	addPaperLayout(doc)
	doc.ModelSpace = append(doc.ModelSpace, &entity.EntLine{Start: entity.Point3{X: -100, Y: 50}, End: entity.Point3{X: 200, Y: 50}})
	r, err := NewPageRenderer(doc, RenderOptions{Width: 1000})
	if err != nil {
		t.Fatal(err)
	}
	paper, err := r.Prepare("paper:200", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := paper.InkBounds([4]float64{97, 74, 103, 76}); !ok {
		t.Fatal("missing model line projected onto paper")
	}
	if _, ok := paper.InkBounds([4]float64{42, 74, 48, 76}); ok {
		t.Fatal("model line leaked outside the paper viewport")
	}
	if _, ok := paper.InkBounds([4]float64{328, 18, 365, 31}); !ok {
		t.Fatal("missing paper title")
	}
	modelBox := [4]float64{10, 40, 90, 60}
	model, err := r.Prepare("model", &modelBox)
	if err != nil {
		t.Fatal(err)
	}
	if model.Viewport() != modelBox {
		t.Fatal(model.Viewport())
	}
	a := PDFPage{Page: model, Width: 200.12345, Height: 100, Rect: [4]float64{10, 12, 170, 52}}
	b := PDFPage{Page: paper, Width: 420, Height: 297, Rect: [4]float64{0, 0, 420, 297}}
	if got, ok := a.Project([4]float64{20, 45, 40, 55}); !ok || got != [4]float64{30, 22, 70, 42} {
		t.Fatalf("project = %v %v", got, ok)
	}
	pdf, err := RenderPagesPDF([]PDFPage{a, b})
	if err != nil {
		t.Fatal(err)
	}
	pdfWellFormed(t, pdf)
	if pdfPageCount(pdf) != 2 || !bytes.Contains(pdf, []byte("/MediaBox [0 0 200.12345 100]")) || bytes.Contains(pdf, []byte("/Subtype /Image")) {
		t.Fatal("wrong page size, count or vector encoding")
	}
	streams := bytes.Join(pdfContentStreams(t, pdf), nil)
	if !bytes.Contains(streams, []byte(" re W n")) || !bytes.Contains(streams, []byte(" l\n")) {
		t.Fatal("missing clip or vector paths")
	}
}

func TestPreparedPageGeometry(t *testing.T) {
	doc := newTestDocument()
	doc.ModelSpace = []any{&entity.EntLine{Start: entity.Point3{X: 10, Y: 10}, End: entity.Point3{X: 90, Y: 90}}, &entity.EntLine{Start: entity.Point3{X: 80, Y: 10}, End: entity.Point3{X: 85, Y: 10}}}
	r, err := NewPageRenderer(doc, RenderOptions{Width: 1000})
	if err != nil {
		t.Fatal(err)
	}
	box := [4]float64{0, 0, 100, 100}
	p, err := r.Prepare("model", &box)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.InkBounds([4]float64{20, 60, 30, 70}); ok {
		t.Fatal("empty corner of diagonal's bounding box contains ink")
	}
	if got, ok := p.InkBounds([4]float64{0, 18, 100, 20}); !ok || math.Abs(got[0]-18) > 0.2 || math.Abs(got[2]-20) > 0.2 || got[0] >= 18 {
		t.Fatalf("diagonal ink = %v, %v", got, ok)
	}
	x, _ := p.BlankBands([4]float64{0, 9, 100, 12})
	if len(x) != 3 || math.Abs(x[1][0]-12) > 0.2 || math.Abs(x[1][1]-80) > 0.2 {
		t.Fatalf("blank x runs = %v", x)
	}
	empty := [4]float64{500, 500, 510, 530}
	ep, err := r.Prepare("model", &empty)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ep.InkBounds(empty); ok {
		t.Fatal("empty page has ink")
	}
	if _, err := r.Prepare("missing", nil); err == nil {
		t.Fatal("unknown layout accepted")
	}
	if _, err := r.Prepare("model", &[4]float64{0, 0, math.Inf(1), 1}); err == nil {
		t.Fatal("infinite viewport accepted")
	}
}

func TestTwistedViewportPreservesModelTextAndEdgeInk(t *testing.T) {
	doc := newTestDocument()
	addPaperLayout(doc)
	vp := doc.Blocks[0x200][5].(*entity.EntViewport)
	vp.Center = entity.Point3{X: 100, Y: 100}
	vp.ViewCtr = entity.Point2{}
	vp.Width = 60
	vp.Height = 6
	vp.ViewSize = 6
	vp.ViewTwist = math.Pi / 2
	// After twisting the first line crosses the long end of the viewport;
	// the second centerline sits just outside the short edge but its ink overlaps it.
	doc.ModelSpace = []any{&entity.EntLine{Start: entity.Point3{X: -1, Y: 25}, End: entity.Point3{X: 1, Y: 25}}, &entity.EntLine{Start: entity.Point3{X: 3.02, Y: 5}, End: entity.Point3{X: 3.02, Y: 12}}}
	r, e := NewPageRenderer(doc, RenderOptions{Width: 1000})
	if e != nil {
		t.Fatal(e)
	}
	box := [4]float64{0, 0, 200, 200}
	p, e := r.Prepare("paper:200", &box)
	if e != nil {
		t.Fatal(e)
	}
	for _, q := range [][4]float64{{124, 99, 126, 101}, {106, 97, 109, 97.1}} {
		if _, ok := p.InkBounds(q); !ok {
			t.Errorf("expected viewport ink in %v", q)
		}
	}
	source := drawing.Primitive{Kind: 1, Lb: drawing.Label{Tx: &drawing.GlyphTextInfo{Ux: 1, Vy: 1, HWorld: 2, RectWidth: 12}}}
	projected := transformPrimitive(source, func(x, y float64) (float64, float64) { return 3 * y, -3 * x }, -math.Pi/2, 3)
	if projected.Lb.Tx.RectWidth/projected.Lb.Tx.HWorld != 6 || projected.Lb.Tx.Uy != -3 {
		t.Errorf("viewport changed local MTEXT wrapping: %+v", projected.Lb.Tx)
	}
}

func TestPageViewportInsideSolid(t *testing.T) {
	doc := newTestDocument()
	addPaperLayout(doc)
	doc.ModelSpace = []any{&entity.EntSolid{P1: entity.Point2{X: -500, Y: -500}, P2: entity.Point2{X: 500, Y: -500}, P3: entity.Point2{X: 500, Y: 500}, P4: entity.Point2{X: -500, Y: 500}}}
	r, err := NewPageRenderer(doc, RenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.Prepare("paper:200", nil)
	if err != nil {
		t.Fatal(err)
	}
	region := [4]float64{95, 73, 105, 78}
	if got, yes := p.InkBounds(region); !yes || got != region {
		t.Fatalf("viewport inside solid: %v, %v", got, yes)
	}
}

func TestPreparedPaperUsesNativeLimitsAndOrientedMedia(t *testing.T) {
	doc := newTestDocument()
	addPaperLayout(doc)
	doc.Blocks[0x200] = []any{&entity.EntLine{Start: entity.Point3{X: 1, Y: 1}, End: entity.Point3{X: 9, Y: 5}}}
	o := doc.InternalObjs[0x300]
	o.Fields = []object.ObjField{{Key: "plotsettings.paper_width", Val: 152.4}, {Key: "plotsettings.paper_height", Val: 254.0}, {Key: "plotsettings.plot_rotation_mode", Val: int64(1)}, {Key: "LIMMIN", Val: []float64{-0.1, -0.2}}, {Key: "LIMMAX", Val: []float64{9.9, 5.8}}}
	r, e := NewPageRenderer(doc, RenderOptions{})
	if e != nil {
		t.Fatal(e)
	}
	p, e := r.Prepare("paper:200", nil)
	if e != nil {
		t.Fatal(e)
	}
	got := p.Viewport()
	if math.Abs(got[0]+0.20) > 0.001 || math.Abs(got[2]-10) > 0.001 || Layouts(doc)[1].PaperSize != [2]float64{254, 152.4} {
		t.Fatalf("native viewport %v, physical paper %v", got, Layouts(doc)[1].PaperSize)
	}
}

func TestPaperLayoutMetadataFollowsBlockReferences(t *testing.T) {
	doc := newTestDocument()
	// DWG R2010 inserts plot setting references before the layout block.
	// An implicit paper entity belongs to block 0x31; a different paper
	// block has explicitly owned entities. Both names can be *Paper_Space.
	for _, h := range []uint64{0x30, 0x31, 0x32} {
		name := "*Paper_Space"
		if h == 0x30 {
			name = "*Model_Space"
		}
		doc.InternalObjs[h] = &object.ObjGeneric{Name: "BLOCK_HEADER", Fields: []object.ObjField{{Key: "name", Val: name}}, Handles: []uint64{h + 0x100}}
	}
	for i, name := range []string{"Model", "Details", "Sections"} {
		doc.InternalObjs[uint64(i+0x40)] = &object.ObjGeneric{Name: "LAYOUT", Handles: []uint64{0, 0, uint64(0x30 + i)}, Fields: []object.ObjField{{Key: "layout_name", Val: name}, {Key: "plotsettings.paper_width", Val: float64(100 + i)}}}
	}
	doc.ByHandle[0x131] = &entity.EntLine{BaseEntity: entity.BaseEntity{Handle: 0x131, Mode: 1}}
	doc.ByHandle[0x132] = &entity.EntLine{BaseEntity: entity.BaseEntity{Handle: 0x132, Mode: 1, Owner: 0x32}}
	layouts := Layouts(doc)
	if len(layouts) != 3 || layouts[1].ID != "paper:0" || layouts[1].Name != "Details" || layouts[2].ID != "paper:32" || layouts[2].Name != "Sections" || layouts[2].PaperSize[0] != 102 {
		t.Fatalf("layouts = %+v", layouts)
	}
}

func TestInkSolidInteriorAndHole(t *testing.T) {
	box := drawing.Box2{MinX: 0, MinY: 0, MaxX: 100, MaxY: 100}
	p := Page{viewport: box}
	layer := inkLayer{clip: box, background: rgbKey{255, 255, 255}}
	// Counterclockwise outer contour and clockwise hole match the PDF nonzero fill.
	layer.recordFill([][]drawing.Stroke{
		{{X1: 10, Y1: 10, X2: 90, Y2: 10}, {X1: 90, Y1: 10, X2: 90, Y2: 90}, {X1: 90, Y1: 90, X2: 10, Y2: 90}, {X1: 10, Y1: 90, X2: 10, Y2: 10}},
		{{X1: 40, Y1: 40, X2: 40, Y2: 60}, {X1: 40, Y1: 60, X2: 60, Y2: 60}, {X1: 60, Y1: 60, X2: 60, Y2: 40}, {X1: 60, Y1: 40, X2: 40, Y2: 40}},
	}, rgbKey{})
	p.ink = []inkLayer{layer}
	if _, ok := p.InkBounds([4]float64{43, 43, 57, 57}); ok {
		t.Fatal("hatch hole filled")
	}
	if got, ok := p.InkBounds([4]float64{12, 47, 82, 53}); !ok || got != [4]float64{12, 47, 82, 53} {
		t.Fatalf("fill bounds = %v, %v", got, ok)
	}
	x, _ := p.BlankBands([4]float64{12, 47, 82, 53})
	if len(x) != 1 || x[0] != [2]float64{40, 60} {
		t.Fatalf("hole bands = %v", x)
	}
}
