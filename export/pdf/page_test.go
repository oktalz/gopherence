package pdf

import "testing"

func TestPrintPDFParams_TaggedSwitch(t *testing.T) {
	p := printPDFParams(false)
	if _, present := p["generateTaggedPDF"]; present {
		t.Error("default params must leave generateTaggedPDF to the embedder (accessible PDFs)")
	}
	if p["printBackground"] != true || p["preferCSSPageSize"] != true {
		t.Error("base params changed")
	}

	p = printPDFParams(true)
	if v, present := p["generateTaggedPDF"]; !present || v != false {
		t.Error("disableTagged must set generateTaggedPDF=false")
	}
}
