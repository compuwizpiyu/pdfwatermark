package pdfwatermark

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

// TestSalesOrderWatermark creates a 5-page "sales orders" PDF template
// and applies "Abhi GMG" watermarks driven by a realistic CSV.
func TestSalesOrderWatermark(t *testing.T) {
	// Simulate a 5-page sales order PDF template:
	//   Page 1: Cover / Summary
	//   Page 2: Order SO-1001 details
	//   Page 3: Order SO-1002 details
	//   Page 4: Order SO-1003 details
	//   Page 5: Terms & Conditions
	pdf := createTestPDF(t, 5)

	// CSV: watermark every page with "Abhi GMG", plus page-specific labels.
	csvData := `page,text,description
*,Abhi GMG,"font:Helvetica, scale:1.2, opacity:0.15, rotation:45, color:0.3 0.3 0.7"
1,SALES ORDER SUMMARY,"font:Helvetica, scale:0.5, opacity:0.1, rotation:0, pos:bc"
2,SO-1001,"font:Courier, scale:0.4, opacity:0.08, rotation:0, pos:tr"
3,SO-1002,"font:Courier, scale:0.4, opacity:0.08, rotation:0, pos:tr"
4,SO-1003,"font:Courier, scale:0.4, opacity:0.08, rotation:0, pos:tr"
5,CONFIDENTIAL - DO NOT DISTRIBUTE,"font:Helvetica, scale:0.3, opacity:0.2, rotation:0, pos:bc"
`

	out := newBuf()
	err := Apply(
		context.Background(),
		bytes.NewReader(pdf),
		strings.NewReader(csvData),
		out,
		WithOnTop(true),
	)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	assertValidPDF(t, out.Bytes())
	t.Logf("Input PDF:  %d bytes (5 pages)", len(pdf))
	t.Logf("Output PDF: %d bytes (watermarked with 'Abhi GMG' on all pages)", out.Len())

	// Verify page count is preserved.
	n, err := PageCount(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatalf("PageCount on output: %v", err)
	}
	if n != 5 {
		t.Errorf("expected 5 pages in output, got %d", n)
	}

	// Write to disk so you can visually inspect.
	if err := os.WriteFile("testdata_sales_orders_watermarked.pdf", out.Bytes(), 0644); err != nil {
		t.Logf("Could not write output PDF to disk: %v (non-fatal)", err)
	} else {
		t.Logf("Written to: testdata_sales_orders_watermarked.pdf — open it to verify watermarks")
	}
}

// TestSalesOrderWatermark_BackgroundMode same scenario but as background watermark.
func TestSalesOrderWatermark_BackgroundMode(t *testing.T) {
	pdf := createTestPDF(t, 3)

	csvData := `page,text,description
*,Abhi GMG,"font:Helvetica, scale:1.5, opacity:0.08, rotation:30, color:0.6 0.6 0.6"
1,INVOICE,"font:Helvetica, scale:0.6, opacity:0.05, rotation:0, pos:tc"
`

	out := newBuf()
	err := Apply(
		context.Background(),
		bytes.NewReader(pdf),
		strings.NewReader(csvData),
		out,
		WithOnTop(false), // background watermark
	)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	assertValidPDF(t, out.Bytes())
	t.Logf("Background watermark output: %d bytes", out.Len())
}
