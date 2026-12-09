// Package gen builds files (XLSX, PDF, PPTX, text formats) from structured,
// LLM-produced data. Port of fileManager.createExcelFile/createPdfFile/
// createPptxFile and gemini.generateFile.
//
// Hardening vs. the original:
//   - The LLM never chooses a path: the file name goes through files.SafeName
//     and is written via os.Root.
//   - Input sizes (rows, columns, slides, characters) are capped so a
//     prompt-injected model cannot produce multi-GB files.
//   - Spreadsheet cells that start with = + - @ are prefixed with ' to block
//     CSV/formula injection when the file is opened in Excel.
//   - Only an allowlisted set of formats can be generated (no .exe/.sh/.js).
package gen

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"

	"github.com/go-pdf/fpdf"
	"github.com/xuri/excelize/v2"
)

const (
	maxRows  = 2000
	maxCols  = 50
	maxCell  = 2000
	maxItems = 60
	maxText  = 20000
	maxTitle = 200
)

// Kinds the LLM may request.
var Kinds = map[string]string{
	"excel": ".xlsx", "xlsx": ".xlsx", "pdf": ".pdf", "pptx": ".pptx", "powerpoint": ".pptx",
	"csv": ".csv", "txt": ".txt", "md": ".md", "html": ".html", "json": ".json",
}

var MIME = map[string]string{
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".pdf":  "application/pdf", ".csv": "text/csv", ".txt": "text/plain", ".md": "text/plain",
	".html": "text/plain", // sent as text so WhatsApp clients never render it inline
	".json": "application/json",
}

// Doc is the structured content the LLM returns (JSON).
type Doc struct {
	Caption  string     `json:"caption"`
	Title    string     `json:"title"`
	Headers  []string   `json:"headers,omitempty"`
	Rows     [][]string `json:"rows,omitempty"`
	Sections []Section  `json:"sections,omitempty"`
	Slides   []Section  `json:"slides,omitempty"`
	Content  string     `json:"content,omitempty"` // for text formats
}

type Section struct {
	Heading string `json:"heading,omitempty"`
	Title   string `json:"title,omitempty"`
	Body    string `json:"body,omitempty"`
	Content string `json:"content,omitempty"`
}

func (s Section) head() string { return clip(first(s.Heading, s.Title), maxTitle) }
func (s Section) text() string { return clip(first(s.Body, s.Content), maxText) }

// Instructions returns the JSON schema prompt for a format.
func Instructions(ext string) string {
	switch ext {
	case ".xlsx", ".csv":
		return `Return ONLY JSON: {"caption":"1 sentence","title":"Sheet name","headers":["Col1",...],"rows":[["v1",...],...]}. Every value is a string. At least 5 rows.`
	case ".pdf":
		return `Return ONLY JSON: {"caption":"1 sentence","title":"Document title","sections":[{"heading":"...","body":"..."}]}. At least 3 sections.`
	case ".pptx":
		return `Return ONLY JSON: {"caption":"1 sentence","title":"Presentation title","slides":[{"title":"...","content":"..."}]}. At least 4 slides.`
	}
	return `Return ONLY JSON: {"caption":"1 sentence","title":"...","content":"the full raw file content"}.`
}

// Parse extracts the first JSON object from LLM output.
func Parse(out string) (*Doc, error) {
	i, j := strings.Index(out, "{"), strings.LastIndex(out, "}")
	if i < 0 || j <= i {
		return nil, errors.New("no JSON in model output")
	}
	var d Doc
	dec := json.NewDecoder(strings.NewReader(out[i : j+1]))
	if err := dec.Decode(&d); err != nil {
		return nil, err
	}
	d.Title, d.Caption = clip(d.Title, maxTitle), clip(d.Caption, 500)
	if len(d.Rows) > maxRows {
		d.Rows = d.Rows[:maxRows]
	}
	if len(d.Sections) > maxItems {
		d.Sections = d.Sections[:maxItems]
	}
	if len(d.Slides) > maxItems {
		d.Slides = d.Slides[:maxItems]
	}
	return &d, nil
}

// Build renders d into the requested format.
func Build(ext string, d *Doc) ([]byte, error) {
	switch ext {
	case ".xlsx":
		return xlsx(d)
	case ".pdf":
		return pdf(d)
	case ".pptx":
		return pptx(d)
	case ".csv":
		var b bytes.Buffer
		w := csv.NewWriter(&b)
		_ = w.Write(cells(d.Headers))
		for _, r := range d.Rows {
			_ = w.Write(cells(r))
		}
		w.Flush()
		return b.Bytes(), w.Error()
	case ".txt", ".md", ".html", ".json":
		return []byte(clip(d.Content, 200000)), nil
	}
	return nil, fmt.Errorf("unsupported format %q", ext)
}

func xlsx(d *Doc) ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	sheet := sheetName(d.Title)
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		return nil, err
	}
	rows := append([][]string{d.Headers}, d.Rows...)
	for ri, r := range rows {
		vals := cells(r)
		row := make([]any, len(vals))
		for i, v := range vals {
			row[i] = v
		}
		cell, _ := excelize.CoordinatesToCellName(1, ri+1)
		if err := f.SetSheetRow(sheet, cell, &row); err != nil {
			return nil, err
		}
	}
	if len(d.Headers) > 0 {
		st, _ := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true, Color: "FFFFFF"},
			Fill: excelize.Fill{Type: "pattern", Color: []string{"2E7D32"}, Pattern: 1}})
		end, _ := excelize.CoordinatesToCellName(min(len(d.Headers), maxCols), 1)
		_ = f.SetCellStyle(sheet, "A1", end, st)
	}
	var b bytes.Buffer
	if err := f.Write(&b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func pdf(d *Doc) ([]byte, error) {
	p := fpdf.New("P", "mm", "A4", "")
	tr := p.UnicodeTranslatorFromDescriptor("") // cp1252; non-Latin runes degrade safely
	p.SetMargins(18, 18, 18)
	p.AddPage()
	p.SetFont("Helvetica", "B", 18)
	p.MultiCell(0, 9, tr(d.Title), "", "L", false)
	p.Ln(4)
	for _, s := range d.Sections {
		p.SetFont("Helvetica", "B", 13)
		p.MultiCell(0, 7, tr(s.head()), "", "L", false)
		p.SetFont("Helvetica", "", 11)
		p.MultiCell(0, 5.5, tr(s.text()), "", "L", false)
		p.Ln(3)
	}
	var b bytes.Buffer
	if err := p.Output(&b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// pptx writes a minimal, valid PresentationML package (title + bullet slides)
// with no external templates, macros or embedded objects.
func pptx(d *Doc) ([]byte, error) {
	slides := append([]Section{{Title: d.Title, Content: d.Caption}}, d.Slides...)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	put := func(name, body string) error {
		w, err := z.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" + body))
		return err
	}
	const ns = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`
	const rels = `http://schemas.openxmlformats.org/officeDocument/2006/relationships/`
	var ct, presRels, sldIDs strings.Builder
	ct.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/><Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/><Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/><Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>`)
	presRels.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="` + rels + `slideMaster" Target="slideMasters/slideMaster1.xml"/><Relationship Id="rId2" Type="` + rels + `theme" Target="theme/theme1.xml"/>`)
	for i, s := range slides {
		n := i + 1
		ct.WriteString(fmt.Sprintf(`<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, n))
		presRels.WriteString(fmt.Sprintf(`<Relationship Id="rId%d" Type="%sslide" Target="slides/slide%d.xml"/>`, n+10, rels, n))
		sldIDs.WriteString(fmt.Sprintf(`<p:sldId id="%d" r:id="rId%d"/>`, 255+n, n+10))
		size := 2800
		if i == 0 {
			size = 4000
		}
		var paras strings.Builder
		for _, line := range strings.Split(s.text(), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				paras.WriteString(`<a:p><a:r><a:rPr lang="en-US" sz="1800"/><a:t>` + html.EscapeString(line) + `</a:t></a:r></a:p>`)
			}
		}
		if paras.Len() == 0 {
			paras.WriteString(`<a:p/>`)
		}
		body := fmt.Sprintf(`<p:sld %s><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>`+
			`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="300000"/><a:ext cx="8229600" cy="1100000"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr><p:txBody><a:bodyPr wrap="square"/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="%d" b="1"/><a:t>%s</a:t></a:r></a:p></p:txBody></p:sp>`+
			`<p:sp><p:nvSpPr><p:cNvPr id="3" name="Body"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="1500000"/><a:ext cx="8229600" cy="4800000"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr><p:txBody><a:bodyPr wrap="square"><a:normAutofit/></a:bodyPr><a:lstStyle/>%s</p:txBody></p:sp>`+
			`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`, ns, size, html.EscapeString(s.head()), paras.String())
		if err := put(fmt.Sprintf("ppt/slides/slide%d.xml", n), body); err != nil {
			return nil, err
		}
		if err := put(fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", n), `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="`+rels+`slideLayout" Target="../slideLayouts/slideLayout1.xml"/></Relationships>`); err != nil {
			return nil, err
		}
	}
	ct.WriteString(`</Types>`)
	presRels.WriteString(`</Relationships>`)
	parts := map[string]string{
		"[Content_Types].xml": ct.String(),
		"_rels/.rels":         `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="` + rels + `officeDocument" Target="ppt/presentation.xml"/></Relationships>`,
		"ppt/presentation.xml": `<p:presentation ` + ns + `><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst><p:sldIdLst>` + sldIDs.String() +
			`</p:sldIdLst><p:sldSz cx="9144000" cy="6858000"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`,
		"ppt/_rels/presentation.xml.rels":              presRels.String(),
		"ppt/slideMasters/slideMaster1.xml":            `<p:sldMaster ` + ns + `><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/></p:spTree></p:cSld><p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/><p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst></p:sldMaster>`,
		"ppt/slideMasters/_rels/slideMaster1.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="` + rels + `slideLayout" Target="../slideLayouts/slideLayout1.xml"/><Relationship Id="rId2" Type="` + rels + `theme" Target="../theme/theme1.xml"/></Relationships>`,
		"ppt/slideLayouts/slideLayout1.xml":            `<p:sldLayout ` + ns + ` type="blank"><p:cSld name="Blank"><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/></p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`,
		"ppt/slideLayouts/_rels/slideLayout1.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="` + rels + `slideMaster" Target="../slideMasters/slideMaster1.xml"/></Relationships>`,
		"ppt/theme/theme1.xml":                         theme,
	}
	for _, name := range []string{"[Content_Types].xml", "_rels/.rels", "ppt/presentation.xml", "ppt/_rels/presentation.xml.rels",
		"ppt/slideMasters/slideMaster1.xml", "ppt/slideMasters/_rels/slideMaster1.xml.rels", "ppt/slideLayouts/slideLayout1.xml",
		"ppt/slideLayouts/_rels/slideLayout1.xml.rels", "ppt/theme/theme1.xml"} {
		if err := put(name, parts[name]); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

const theme = `<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Wabot"><a:themeElements><a:clrScheme name="Wabot"><a:dk1><a:srgbClr val="1B1B1B"/></a:dk1><a:lt1><a:srgbClr val="FFFFFF"/></a:lt1><a:dk2><a:srgbClr val="1B5E20"/></a:dk2><a:lt2><a:srgbClr val="F1F8E9"/></a:lt2><a:accent1><a:srgbClr val="2E7D32"/></a:accent1><a:accent2><a:srgbClr val="00897B"/></a:accent2><a:accent3><a:srgbClr val="F9A825"/></a:accent3><a:accent4><a:srgbClr val="6D4C41"/></a:accent4><a:accent5><a:srgbClr val="1565C0"/></a:accent5><a:accent6><a:srgbClr val="AD1457"/></a:accent6><a:hlink><a:srgbClr val="1565C0"/></a:hlink><a:folHlink><a:srgbClr val="6A1B9A"/></a:folHlink></a:clrScheme><a:fontScheme name="Wabot"><a:majorFont><a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/></a:majorFont><a:minorFont><a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/></a:minorFont></a:fontScheme><a:fmtScheme name="Wabot"><a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:fillStyleLst><a:lnStyleLst><a:ln w="9525"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="9525"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="9525"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln></a:lnStyleLst><a:effectStyleLst><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle></a:effectStyleLst><a:bgFillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:bgFillStyleLst></a:fmtScheme></a:themeElements></a:theme>`

// cells clips, bounds and neutralizes formula injection.
func cells(r []string) []string {
	if len(r) > maxCols {
		r = r[:maxCols]
	}
	out := make([]string, len(r))
	for i, v := range r {
		v = clip(v, maxCell)
		if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
			v = "'" + v
		}
		out[i] = v
	}
	return out
}

func sheetName(t string) string {
	t = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`[]:*?/\`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(t))
	if r := []rune(t); len(r) > 31 {
		t = string(r[:31])
	}
	if t == "" {
		t = "Sheet1"
	}
	return t
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
