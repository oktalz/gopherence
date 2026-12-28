package pdf

import "testing"

func TestPrintPDFParams_TaggedSwitch(t *testing.T) {
	p := printPDFParams(false)
	on := func(key string) bool { v, _ := p[key].(bool); return v }
	if _, present := p["generateTaggedPDF"]; present {
		t.Error("default params must leave generateTaggedPDF to the embedder (accessible PDFs)")
	}
	if !on("printBackground") || !on("preferCSSPageSize") {
		t.Error("base params changed")
	}

	p = printPDFParams(true)
	if v, isBool := p["generateTaggedPDF"].(bool); !isBool || v {
		t.Error("disableTagged must set generateTaggedPDF=false")
	}
}
