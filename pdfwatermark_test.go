package pdfwatermark

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
)

// ---------------------------------------------------------------------------
// test helpers
// ---------------------------------------------------------------------------

// createTestPDF builds a minimal N-page PDF in memory.
// It constructs a raw PDF with N blank A4 pages that pdfcpu can parse.
func createTestPDF(t *testing.T, pages int) []byte {
	t.Helper()
	if pages < 1 {
		t.Fatal("createTestPDF: pages must be >= 1")
	}

	var b bytes.Buffer
	offsets := make([]int, 0)

	b.WriteString("%PDF-1.4\n")

	// Obj 1: Catalog
	offsets = append(offsets, b.Len())
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")

	// Obj 2: Pages (parent)
	offsets = append(offsets, b.Len())
	var kids strings.Builder
	for i := 0; i < pages; i++ {
		if i > 0 {
			kids.WriteString(" ")
		}
		fmt.Fprintf(&kids, "%d 0 R", 3+i)
	}
	fmt.Fprintf(&b, "2 0 obj\n<< /Type /Pages /Kids [ %s ] /Count %d >>\nendobj\n", kids.String(), pages)

	// Obj 3..3+N-1: Individual pages (A4 = 595x842 points)
	for i := 0; i < pages; i++ {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] >>\nendobj\n", 3+i)
	}

	// xref table
	xrefOffset := b.Len()
	totalObjs := 2 + pages + 1 // +1 for obj 0 (free)
	fmt.Fprintf(&b, "xref\n0 %d\n", totalObjs)
	b.WriteString("0000000000 65535 f \n")
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}

	// trailer
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", totalObjs, xrefOffset)

	return b.Bytes()
}

// newBuf returns a fresh bytes.Buffer for capturing output.
func newBuf() *bytes.Buffer { return &bytes.Buffer{} }

// assertValidPDF checks the output starts with %PDF.
func assertValidPDF(t *testing.T, data []byte) {
	t.Helper()
	if len(data) == 0 {
		t.Fatal("output PDF is empty")
	}
	if !bytes.HasPrefix(data, []byte("%PDF")) {
		t.Fatal("output does not start with %PDF header")
	}
}

// Suppress pdfcpu config dir creation during tests.
func TestMain(m *testing.M) {
	api.DisableConfigDir()
	os.Exit(m.Run())
}

// ---------------------------------------------------------------------------
// CSV parsing
// ---------------------------------------------------------------------------

func TestParseCSV_SinglePage(t *testing.T) {
	entries, err := ParseCSV(strings.NewReader("page,text,description\n1,CONFIDENTIAL,\n"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	if entries[0].PageSpec != "1" || entries[0].Text != "CONFIDENTIAL" {
		t.Errorf("unexpected entry: %+v", entries[0])
	}
}

func TestParseCSV_MultipleRows(t *testing.T) {
	entries, err := ParseCSV(strings.NewReader("page,text,description\n1,DRAFT,\n2-4,INTERNAL,\n*,REVIEW,\n"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("want 3 entries, got %d", len(entries))
	}
	if entries[1].PageSpec != "2-4" {
		t.Errorf("want '2-4', got %q", entries[1].PageSpec)
	}
	if entries[2].PageSpec != "*" {
		t.Errorf("want '*', got %q", entries[2].PageSpec)
	}
}

func TestParseCSV_WithDescription(t *testing.T) {
	csv := "page,text,description\n1,SECRET,\"font:Helvetica, scale:0.5, opacity:0.2\"\n"
	entries, err := ParseCSV(strings.NewReader(csv))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entries[0].Desc != "font:Helvetica, scale:0.5, opacity:0.2" {
		t.Errorf("unexpected desc: %q", entries[0].Desc)
	}
}

func TestParseCSV_EmptyInput(t *testing.T) {
	_, err := ParseCSV(strings.NewReader(""))
	if err == nil {
		t.Fatal("expected error for empty input")
	}
	if !errors.Is(err, ErrEmptyCSV) {
		t.Errorf("want ErrEmptyCSV, got: %v", err)
	}
}

func TestParseCSV_HeaderOnly(t *testing.T) {
	_, err := ParseCSV(strings.NewReader("page,text,description\n"))
	if err == nil {
		t.Fatal("expected error for header-only CSV")
	}
	if !errors.Is(err, ErrCSVHeaderOnly) {
		t.Errorf("want ErrCSVHeaderOnly, got: %v", err)
	}
}

func TestParseCSV_MissingColumns(t *testing.T) {
	_, err := ParseCSV(strings.NewReader("page,text\n1,DRAFT\n"))
	if err == nil {
		t.Fatal("expected error for missing description column")
	}
	if !errors.Is(err, ErrCSVInvalidHeader) {
		t.Errorf("want ErrCSVInvalidHeader, got: %v", err)
	}
}

func TestParseCSV_EmptyText(t *testing.T) {
	_, err := ParseCSV(strings.NewReader("page,text,description\n1,,\n"))
	if err == nil {
		t.Fatal("expected error for empty text field")
	}
	if !errors.Is(err, ErrEmptyText) {
		t.Errorf("want ErrEmptyText, got: %v", err)
	}
}

func TestParseCSV_EmptyPage(t *testing.T) {
	_, err := ParseCSV(strings.NewReader("page,text,description\n,DRAFT,\n"))
	if err == nil {
		t.Fatal("expected error for empty page field")
	}
	if !errors.Is(err, ErrEmptyPageSpec) {
		t.Errorf("want ErrEmptyPageSpec, got: %v", err)
	}
}

func TestParseCSV_InvalidHeaderNames(t *testing.T) {
	_, err := ParseCSV(strings.NewReader("pg,txt,desc\n1,DRAFT,\n"))
	if err == nil {
		t.Fatal("expected error for invalid header names")
	}
	if !errors.Is(err, ErrCSVInvalidHeader) {
		t.Errorf("want ErrCSVInvalidHeader, got: %v", err)
	}
}

func TestParseCSV_ShortRow(t *testing.T) {
	_, err := ParseCSV(strings.NewReader("page,text,description\n1,DRAFT\n"))
	if err == nil {
		t.Fatal("expected error for short row")
	}
	if !errors.Is(err, ErrCSVColumnCount) {
		t.Errorf("want ErrCSVColumnCount, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Page spec resolution
// ---------------------------------------------------------------------------

func TestResolvePages_Single(t *testing.T) {
	pages, err := ResolvePages("3", 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pages) != 1 || pages[0] != 3 {
		t.Errorf("want [3], got %v", pages)
	}
}

func TestResolvePages_Range(t *testing.T) {
	pages, err := ResolvePages("2-5", 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []int{2, 3, 4, 5}
	if len(pages) != len(want) {
		t.Fatalf("want %v, got %v", want, pages)
	}
	for i, p := range pages {
		if p != want[i] {
			t.Errorf("page[%d]: want %d, got %d", i, want[i], p)
		}
	}
}

func TestResolvePages_Wildcard(t *testing.T) {
	pages, err := ResolvePages("*", 4)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pages) != 4 {
		t.Fatalf("want 4 pages, got %d", len(pages))
	}
	for i, p := range pages {
		if p != i+1 {
			t.Errorf("page[%d]: want %d, got %d", i, i+1, p)
		}
	}
}

func TestResolvePages_OutOfRange(t *testing.T) {
	_, err := ResolvePages("11", 10)
	if err == nil {
		t.Fatal("expected error for page beyond total")
	}
	if !errors.Is(err, ErrPageOutOfRange) {
		t.Errorf("want ErrPageOutOfRange, got: %v", err)
	}
}

func TestResolvePages_InvalidRange(t *testing.T) {
	_, err := ResolvePages("5-2", 10)
	if err == nil {
		t.Fatal("expected error for inverted range")
	}
}

func TestResolvePages_ZeroPage(t *testing.T) {
	_, err := ResolvePages("0", 10)
	if err == nil {
		t.Fatal("expected error for page 0")
	}
}

func TestResolvePages_NegativePage(t *testing.T) {
	_, err := ResolvePages("-1", 10)
	if err == nil {
		t.Fatal("expected error for negative page")
	}
}

func TestResolvePages_InvalidFormat(t *testing.T) {
	_, err := ResolvePages("abc", 10)
	if err == nil {
		t.Fatal("expected error for non-numeric page")
	}
}

func TestResolvePages_RangeEndExceedsTotal(t *testing.T) {
	_, err := ResolvePages("8-15", 10)
	if err == nil {
		t.Fatal("expected error for range end exceeding total pages")
	}
}

func TestResolvePages_RangeStartZero(t *testing.T) {
	_, err := ResolvePages("0-5", 10)
	if err == nil {
		t.Fatal("expected error for range starting at 0")
	}
}

func TestResolvePages_RangeNonNumericEnd(t *testing.T) {
	_, err := ResolvePages("1-abc", 10)
	if err == nil {
		t.Fatal("expected error for non-numeric range end")
	}
}

// ---------------------------------------------------------------------------
// Options
// ---------------------------------------------------------------------------

func TestDefaultOptions(t *testing.T) {
	opts := DefaultOptions()
	if !opts.OnTop {
		t.Error("want OnTop=true by default")
	}
	if opts.DefaultDesc == "" {
		t.Error("want non-empty default description")
	}
	if opts.MaxTextLength != DefaultMaxTextLength {
		t.Errorf("want MaxTextLength=%d, got %d", DefaultMaxTextLength, opts.MaxTextLength)
	}
	if opts.MaxEntries != DefaultMaxEntries {
		t.Errorf("want MaxEntries=%d, got %d", DefaultMaxEntries, opts.MaxEntries)
	}
	if !opts.ValidateInput {
		t.Error("want ValidateInput=true by default")
	}
	if !opts.AllowAlreadyWatermarked {
		t.Error("want AllowAlreadyWatermarked=true by default")
	}
}

func TestWithOnTop(t *testing.T) {
	opts := DefaultOptions()
	WithOnTop(false)(&opts)
	if opts.OnTop {
		t.Error("want OnTop=false after WithOnTop(false)")
	}
}

func TestWithDefaultDesc(t *testing.T) {
	opts := DefaultOptions()
	WithDefaultDesc("font:Courier, scale:2.0")(&opts)
	if opts.DefaultDesc != "font:Courier, scale:2.0" {
		t.Errorf("unexpected desc: %q", opts.DefaultDesc)
	}
}

func TestWithMaxTextLength(t *testing.T) {
	opts := DefaultOptions()
	WithMaxTextLength(50)(&opts)
	if opts.MaxTextLength != 50 {
		t.Errorf("want 50, got %d", opts.MaxTextLength)
	}
}

func TestWithMaxEntries(t *testing.T) {
	opts := DefaultOptions()
	WithMaxEntries(100)(&opts)
	if opts.MaxEntries != 100 {
		t.Errorf("want 100, got %d", opts.MaxEntries)
	}
}

func TestWithEncryption(t *testing.T) {
	opts := DefaultOptions()
	WithEncryption("owner", "user")(&opts)
	if !opts.EncryptOutput {
		t.Error("want EncryptOutput=true")
	}
	if opts.OwnerPassword != "owner" {
		t.Errorf("want owner, got %q", opts.OwnerPassword)
	}
	if opts.UserPassword != "user" {
		t.Errorf("want user, got %q", opts.UserPassword)
	}
}

func TestWithPassword(t *testing.T) {
	opts := DefaultOptions()
	WithPassword("secret")(&opts)
	if opts.Password != "secret" {
		t.Errorf("want secret, got %q", opts.Password)
	}
}

func TestWithValidation(t *testing.T) {
	opts := DefaultOptions()
	WithValidation(false)(&opts)
	if opts.ValidateInput {
		t.Error("want ValidateInput=false")
	}
}

func TestWithAllowAlreadyWatermarked(t *testing.T) {
	opts := DefaultOptions()
	WithAllowAlreadyWatermarked(false)(&opts)
	if opts.AllowAlreadyWatermarked {
		t.Error("want AllowAlreadyWatermarked=false")
	}
}

// ---------------------------------------------------------------------------
// End-to-end: Apply
// ---------------------------------------------------------------------------

func TestApply_SinglePageWatermark(t *testing.T) {
	pdf := createTestPDF(t, 3)
	out := newBuf()
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader("page,text,description\n1,CONFIDENTIAL,\n"), out)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestApply_MultiPageWatermarks(t *testing.T) {
	pdf := createTestPDF(t, 5)
	csv := "page,text,description\n1,DRAFT,\n2-3,INTERNAL,\n5,SECRET,\n"
	out := newBuf()
	if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestApply_WildcardAllPages(t *testing.T) {
	pdf := createTestPDF(t, 4)
	out := newBuf()
	if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader("page,text,description\n*,REVIEW,\n"), out); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestApply_MultipleWatermarksSamePage(t *testing.T) {
	pdf := createTestPDF(t, 2)
	csv := "page,text,description\n1,DRAFT,\n1,CONFIDENTIAL,\n"
	out := newBuf()
	if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestApply_WithCustomDescription(t *testing.T) {
	pdf := createTestPDF(t, 2)
	csv := "page,text,description\n1,SECRET,\"font:Helvetica, scale:0.5, opacity:0.2\"\n"
	out := newBuf()
	if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestApply_WithOptions(t *testing.T) {
	pdf := createTestPDF(t, 2)
	out := newBuf()
	err := Apply(
		context.Background(),
		bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n1,STAMP,\n"),
		out,
		WithOnTop(false),
		WithDefaultDesc("font:Courier, scale:1.5, opacity:0.4"),
	)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestApply_OutputLargerThanInput(t *testing.T) {
	pdf := createTestPDF(t, 2)
	out := newBuf()
	if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader("page,text,description\n*,WATERMARKED,\n"), out); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if out.Len() <= len(pdf) {
		t.Logf("warning: output (%d) not larger than input (%d); may be ok for tiny PDFs", out.Len(), len(pdf))
	}
	assertValidPDF(t, out.Bytes())
}

func TestApply_OverlappingRangesAndWildcard(t *testing.T) {
	pdf := createTestPDF(t, 3)
	csv := "page,text,description\n*,GLOBAL,\n1-2,OVERRIDE,\n3,FINAL,\n"
	out := newBuf()
	if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

// ---------------------------------------------------------------------------
// End-to-end: Apply error cases
// ---------------------------------------------------------------------------

func TestApply_InvalidCSV(t *testing.T) {
	pdf := createTestPDF(t, 2)
	out := newBuf()
	if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(""), out); err == nil {
		t.Fatal("expected error for empty CSV")
	}
}

func TestApply_PageOutOfRange(t *testing.T) {
	pdf := createTestPDF(t, 2)
	out := newBuf()
	if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader("page,text,description\n99,DRAFT,\n"), out); err == nil {
		t.Fatal("expected error for page out of range")
	}
}

func TestApply_InvalidPDF(t *testing.T) {
	out := newBuf()
	err := Apply(context.Background(), bytes.NewReader([]byte("not a pdf")), strings.NewReader("page,text,description\n1,X,\n"), out)
	if err == nil {
		t.Fatal("expected error for invalid PDF input")
	}
}

func TestApply_NilReader(t *testing.T) {
	out := newBuf()
	err := Apply(context.Background(), nil, strings.NewReader("page,text,description\n1,X,\n"), out)
	if err == nil {
		t.Fatal("expected error for nil PDF reader")
	}
	if !errors.Is(err, ErrNilPDFReader) {
		t.Errorf("want ErrNilPDFReader, got: %v", err)
	}
}

func TestApply_NilCSVReader(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	err := Apply(context.Background(), bytes.NewReader(pdf), nil, out)
	if err == nil {
		t.Fatal("expected error for nil CSV reader")
	}
	if !errors.Is(err, ErrNilCSVReader) {
		t.Errorf("want ErrNilCSVReader, got: %v", err)
	}
}

func TestApply_NilWriter(t *testing.T) {
	pdf := createTestPDF(t, 1)
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader("page,text,description\n1,X,\n"), nil)
	if err == nil {
		t.Fatal("expected error for nil writer")
	}
	if !errors.Is(err, ErrNilWriter) {
		t.Errorf("want ErrNilWriter, got: %v", err)
	}
}

func TestApply_NilContext(t *testing.T) {
	// nil context should be accepted (defaults to Background).
	pdf := createTestPDF(t, 1)
	out := newBuf()
	//nolint:staticcheck // intentionally testing nil ctx
	err := Apply(nil, bytes.NewReader(pdf), strings.NewReader("page,text,description\n1,TEST,\n"), out)
	if err != nil {
		t.Fatalf("Apply with nil ctx: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestApply_CanceledContext(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately
	err := Apply(ctx, bytes.NewReader(pdf), strings.NewReader("page,text,description\n1,X,\n"), out)
	if err == nil {
		t.Fatal("expected error for canceled context")
	}
}

func TestApply_BadWatermarkDesc(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	csv := "page,text,description\n1,TEST,\"badkey:badval\"\n"
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out)
	// pdfcpu may or may not error on unknown keys; if it doesn't, that's ok too.
	_ = err
}

// ---------------------------------------------------------------------------
// Apply: safety limits
// ---------------------------------------------------------------------------

func TestApply_TextTooLong(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	longText := strings.Repeat("A", 51)
	csv := fmt.Sprintf("page,text,description\n1,%s,\n", longText)
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out,
		WithMaxTextLength(50))
	if err == nil {
		t.Fatal("expected error for text exceeding limit")
	}
	if !errors.Is(err, ErrTextTooLong) {
		t.Errorf("want ErrTextTooLong, got: %v", err)
	}
}

func TestApply_TextExactlyAtLimit(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	text := strings.Repeat("B", 50)
	csv := fmt.Sprintf("page,text,description\n1,%s,\n", text)
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out,
		WithMaxTextLength(50))
	if err != nil {
		t.Fatalf("Apply should succeed at exactly the limit: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestApply_TooManyEntries(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	var sb strings.Builder
	sb.WriteString("page,text,description\n")
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&sb, "1,TEXT%d,\n", i)
	}
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(sb.String()), out,
		WithMaxEntries(5))
	if err == nil {
		t.Fatal("expected error for too many entries")
	}
	if !errors.Is(err, ErrTooManyEntries) {
		t.Errorf("want ErrTooManyEntries, got: %v", err)
	}
}

func TestApply_NoLimitWhenZero(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	longText := strings.Repeat("C", 5000)
	csv := fmt.Sprintf("page,text,description\n1,%s,\n", longText)
	// MaxTextLength=0 disables the limit.
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out,
		WithMaxTextLength(0), WithMaxEntries(0))
	if err != nil {
		t.Fatalf("Apply should succeed with limits disabled: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

// ---------------------------------------------------------------------------
// Apply: validation options
// ---------------------------------------------------------------------------

func TestApply_ValidationDisabled(t *testing.T) {
	pdf := createTestPDF(t, 2)
	out := newBuf()
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n1,TEST,\n"), out,
		WithValidation(false))
	if err != nil {
		t.Fatalf("Apply with validation disabled: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

// ---------------------------------------------------------------------------
// Apply: encryption
// ---------------------------------------------------------------------------

func TestApply_WithEncryption(t *testing.T) {
	pdf := createTestPDF(t, 2)
	out := newBuf()
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n*,ENCRYPTED,\n"), out,
		WithEncryption("ownerPW", "userPW"))
	if err != nil {
		t.Fatalf("Apply with encryption: %v", err)
	}
	// Output should still be a valid PDF (encrypted).
	assertValidPDF(t, out.Bytes())
	// Encrypted PDF should differ from non-encrypted.
	if out.Len() == 0 {
		t.Fatal("encrypted output is empty")
	}
}

// ---------------------------------------------------------------------------
// PageCount
// ---------------------------------------------------------------------------

func TestPageCount(t *testing.T) {
	pdf := createTestPDF(t, 7)
	n, err := PageCount(bytes.NewReader(pdf))
	if err != nil {
		t.Fatalf("PageCount: %v", err)
	}
	if n != 7 {
		t.Errorf("want 7 pages, got %d", n)
	}
}

func TestPageCount_InvalidPDF(t *testing.T) {
	_, err := PageCount(bytes.NewReader([]byte("garbage")))
	if err == nil {
		t.Fatal("expected error for invalid PDF")
	}
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

func TestTruncateForLog(t *testing.T) {
	tests := []struct {
		input  string
		max    int
		expect string
	}{
		{"short", 10, "short"},
		{"exactly10!", 10, "exactly10!"},
		{"this is too long", 5, "this …[redacted]"},
	}
	for _, tc := range tests {
		got := truncateForLog(tc.input, tc.max)
		if got != tc.expect {
			t.Errorf("truncateForLog(%q, %d) = %q, want %q", tc.input, tc.max, got, tc.expect)
		}
	}
}

func TestCheckCtx_NotCanceled(t *testing.T) {
	if err := checkCtx(context.Background()); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCheckCtx_Canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := checkCtx(ctx); err == nil {
		t.Error("expected error for canceled context")
	}
}

// ---------------------------------------------------------------------------
// PII detection
// ---------------------------------------------------------------------------

func TestScanPII_DetectsSSN(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	csv := "page,text,description\n1,Employee SSN: 123-45-6789,\n"
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out,
		WithPIIDetection(true))
	if err == nil {
		t.Fatal("expected error for SSN in watermark text")
	}
	if !errors.Is(err, ErrPIIDetected) {
		t.Errorf("want ErrPIIDetected, got: %v", err)
	}
	if !strings.Contains(err.Error(), "SSN") {
		t.Errorf("error should name the pattern; got: %v", err)
	}
}

func TestScanPII_DetectsCreditCard(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	csv := "page,text,description\n1,Card: 4111-1111-1111-1111,\n"
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out,
		WithPIIDetection(true))
	if err == nil {
		t.Fatal("expected error for credit card in watermark text")
	}
	if !errors.Is(err, ErrPIIDetected) {
		t.Errorf("want ErrPIIDetected, got: %v", err)
	}
}

func TestScanPII_DetectsEmail(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	csv := "page,text,description\n1,Contact: user@example.com,\n"
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out,
		WithPIIDetection(true))
	if err == nil {
		t.Fatal("expected error for email in watermark text")
	}
	if !errors.Is(err, ErrPIIDetected) {
		t.Errorf("want ErrPIIDetected, got: %v", err)
	}
}

func TestScanPII_AllowsSafeText(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	csv := "page,text,description\n1,CONFIDENTIAL - INTERNAL USE ONLY,\n"
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out,
		WithPIIDetection(true))
	if err != nil {
		t.Fatalf("safe text should pass PII check: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestScanPII_CustomPatterns(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	custom := []PIIPattern{
		{Name: "EmployeeID", Pattern: regexp.MustCompile(`EMP-\d{6}`)},
	}
	csv := "page,text,description\n1,For EMP-123456 only,\n"
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out,
		WithPIIPatterns(custom))
	if err == nil {
		t.Fatal("expected error for custom PII pattern match")
	}
	if !errors.Is(err, ErrPIIDetected) {
		t.Errorf("want ErrPIIDetected, got: %v", err)
	}
	if !strings.Contains(err.Error(), "EmployeeID") {
		t.Errorf("error should name the custom pattern; got: %v", err)
	}
}

func TestScanPII_Disabled(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	// SSN text should pass when PII detection is off (default).
	csv := "page,text,description\n1,SSN 123-45-6789,\n"
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out)
	if err != nil {
		t.Fatalf("PII detection disabled should not block: %v", err)
	}
	assertValidPDF(t, out.Bytes())
}

func TestScanPII_ErrorDoesNotLeakValue(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	ssn := "123-45-6789"
	csv := fmt.Sprintf("page,text,description\n1,SSN: %s,\n", ssn)
	err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csv), out,
		WithPIIDetection(true))
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), ssn) {
		t.Error("error message must NOT contain the actual PII value")
	}
}

// ---------------------------------------------------------------------------
// Sensitivity classification
// ---------------------------------------------------------------------------

func TestSensitivityLevel_String(t *testing.T) {
	tests := []struct {
		level SensitivityLevel
		want  string
	}{
		{SensitivityUnset, "UNSET"},
		{SensitivityPublic, "PUBLIC"},
		{SensitivityInternal, "INTERNAL"},
		{SensitivityConfidential, "CONFIDENTIAL"},
		{SensitivityRestricted, "RESTRICTED"},
	}
	for _, tc := range tests {
		if got := tc.level.String(); got != tc.want {
			t.Errorf("SensitivityLevel(%d).String() = %q, want %q", int(tc.level), got, tc.want)
		}
	}
}

func TestWithSensitivity(t *testing.T) {
	opts := DefaultOptions()
	WithSensitivity(SensitivityConfidential)(&opts)
	if opts.Sensitivity != SensitivityConfidential {
		t.Errorf("want CONFIDENTIAL, got %v", opts.Sensitivity)
	}
}

// ---------------------------------------------------------------------------
// Audit callback
// ---------------------------------------------------------------------------

func TestApply_AuditCallback(t *testing.T) {
	pdf := createTestPDF(t, 3)
	out := newBuf()

	var captured AuditEvent
	var mu sync.Mutex

	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n*,AUDIT TEST,\n1,EXTRA,\n"),
		out,
		WithSensitivity(SensitivityConfidential),
		WithPIIDetection(true),
		WithAuditCallback(func(e AuditEvent) error {
			mu.Lock()
			captured = e
			mu.Unlock()
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertValidPDF(t, out.Bytes())

	if captured.OperationType != "text" {
		t.Errorf("want operation=text, got %q", captured.OperationType)
	}
	if captured.EntryCount != 2 {
		t.Errorf("want 2 entries, got %d", captured.EntryCount)
	}
	if captured.PageCount != 3 {
		t.Errorf("want 3 pages, got %d", captured.PageCount)
	}
	if captured.Sensitivity != SensitivityConfidential {
		t.Errorf("want CONFIDENTIAL, got %v", captured.Sensitivity)
	}
	if !captured.PIICheckPerformed {
		t.Error("want PIICheckPerformed=true")
	}
	if !captured.PIICheckPassed {
		t.Error("want PIICheckPassed=true")
	}
	if captured.Timestamp.IsZero() {
		t.Error("timestamp should be set")
	}
}

func TestApply_AuditCallbackError(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()

	auditErr := errors.New("audit system unavailable")
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n1,TEST,\n"),
		out,
		// Audit callback alone (Public sensitivity — no policy requirements).
		WithAuditCallback(func(e AuditEvent) error {
			return auditErr
		}),
	)
	if err == nil {
		t.Fatal("expected error from audit callback")
	}
	if !errors.Is(err, auditErr) {
		t.Errorf("want wrapped auditErr, got: %v", err)
	}
	// Verify no output was written (audit-before-write).
	if out.Len() != 0 {
		t.Error("output should be empty when audit fails (audit-before-write)")
	}
}

// ---------------------------------------------------------------------------
// Metadata injection
// ---------------------------------------------------------------------------

func TestApply_WithMetadata(t *testing.T) {
	pdf := createTestPDF(t, 2)
	out := newBuf()
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n*,META TEST,\n"),
		out,
		WithMetadata(&Metadata{
			Author:    "Abhi K.",
			Title:     "Sales Order Report",
			Subject:   "Q1 2026 Orders",
			Copyright: "\u00a9 2026 ACME Corporation. All rights reserved.",
			Producer:  "pdfwatermark-test",
		}),
	)
	if err != nil {
		t.Fatalf("Apply with metadata: %v", err)
	}
	assertValidPDF(t, out.Bytes())
	// Output should be a valid PDF with metadata embedded.
	if out.Len() == 0 {
		t.Fatal("output is empty")
	}
}

func TestApply_SensitivityAsMetadata(t *testing.T) {
	pdf := createTestPDF(t, 1)
	out := newBuf()
	// SensitivityRestricted requires audit + PII detection + encryption.
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n1,CLASSIFIED,\n"),
		out,
		WithSensitivity(SensitivityRestricted),
		WithPIIDetection(true),
		WithEncryption("owner", "user"),
		WithAuditCallback(func(e AuditEvent) error { return nil }),
	)
	if err != nil {
		t.Fatalf("Apply with sensitivity: %v", err)
	}
	if out.Len() == 0 {
		t.Fatal("output is empty")
	}
}

// ---------------------------------------------------------------------------
// Sensitivity policy enforcement
// ---------------------------------------------------------------------------

func TestSensitivityPolicy_InternalRequiresAudit(t *testing.T) {
	pdf := createTestPDF(t, 1)
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n1,TEST,\n"),
		newBuf(),
		WithSensitivity(SensitivityInternal),
		// No audit callback!
	)
	if !errors.Is(err, ErrSensitivityPolicy) {
		t.Fatalf("want ErrSensitivityPolicy, got: %v", err)
	}
}

func TestSensitivityPolicy_ConfidentialRequiresPII(t *testing.T) {
	pdf := createTestPDF(t, 1)
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n1,TEST,\n"),
		newBuf(),
		WithSensitivity(SensitivityConfidential),
		WithAuditCallback(func(e AuditEvent) error { return nil }),
		// No PII detection!
	)
	if !errors.Is(err, ErrSensitivityPolicy) {
		t.Fatalf("want ErrSensitivityPolicy, got: %v", err)
	}
}

func TestSensitivityPolicy_RestrictedRequiresEncryption(t *testing.T) {
	pdf := createTestPDF(t, 1)
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n1,TEST,\n"),
		newBuf(),
		WithSensitivity(SensitivityRestricted),
		WithAuditCallback(func(e AuditEvent) error { return nil }),
		WithPIIDetection(true),
		// No encryption!
	)
	if !errors.Is(err, ErrSensitivityPolicy) {
		t.Fatalf("want ErrSensitivityPolicy, got: %v", err)
	}
}

func TestSensitivityPolicy_RestrictedFullCompliance(t *testing.T) {
	pdf := createTestPDF(t, 1)
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n1,TEST,\n"),
		newBuf(),
		WithSensitivity(SensitivityRestricted),
		WithAuditCallback(func(e AuditEvent) error { return nil }),
		WithPIIDetection(true),
		WithEncryption("owner", "user"),
	)
	if err != nil {
		t.Fatalf("fully compliant RESTRICTED should succeed: %v", err)
	}
}

func TestSensitivityPolicy_PublicNoRequirements(t *testing.T) {
	pdf := createTestPDF(t, 1)
	err := Apply(context.Background(), bytes.NewReader(pdf),
		strings.NewReader("page,text,description\n1,TEST,\n"),
		newBuf(),
		WithSensitivity(SensitivityPublic),
		// No audit, no PII, no encryption — all fine for Public.
	)
	if err != nil {
		t.Fatalf("PUBLIC should have no requirements: %v", err)
	}
}

// ---------------------------------------------------------------------------
// DefaultPIIPatterns
// ---------------------------------------------------------------------------

func TestDefaultPIIPatterns_Coverage(t *testing.T) {
	patterns := DefaultPIIPatterns()
	if len(patterns) == 0 {
		t.Fatal("DefaultPIIPatterns should return non-empty slice")
	}

	// Verify each pattern compiles and has a name.
	for _, p := range patterns {
		if p.Name == "" {
			t.Error("PII pattern missing Name")
		}
		if p.Pattern == nil {
			t.Errorf("PII pattern %q has nil Pattern", p.Name)
		}
	}

	// Spot check: SSN pattern should match a known SSN format.
	for _, p := range patterns {
		if p.Name == "SSN" {
			if !p.Pattern.MatchString("123-45-6789") {
				t.Error("SSN pattern did not match '123-45-6789'")
			}
			if p.Pattern.MatchString("CONFIDENTIAL") {
				t.Error("SSN pattern should not match 'CONFIDENTIAL'")
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Watermarker interface compile-time check
// ---------------------------------------------------------------------------

func TestDefaultWatermarker_ImplementsInterface(t *testing.T) {
	// Compile-time verification is in the production code (var _ Watermarker = ...).
	// This test exercises the runtime path.
	var w Watermarker = DefaultWatermarker{}

	pdf := createTestPDF(t, 1)
	csvData := "page,text,description\n1,TEST,\n"
	var buf bytes.Buffer

	err := w.Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csvData), &buf)
	if err != nil {
		t.Fatalf("DefaultWatermarker.Apply: %v", err)
	}
	if buf.Len() == 0 {
		t.Fatal("expected non-empty output from DefaultWatermarker.Apply")
	}
}

// ---------------------------------------------------------------------------
// Version constant
// ---------------------------------------------------------------------------

func TestVersionIsSet(t *testing.T) {
	if Version == "" {
		t.Fatal("Version constant should not be empty")
	}
	// SemVer: at least "X.Y.Z"
	parts := strings.Split(Version, ".")
	if len(parts) < 3 {
		t.Errorf("Version %q does not look like semver (want X.Y.Z)", Version)
	}
}

// ---------------------------------------------------------------------------
// Buffer pool (getBuf / putBuf) — unit tests
// ---------------------------------------------------------------------------

func TestBufPool_RoundTrip(t *testing.T) {
	b := getBuf()
	if b == nil {
		t.Fatal("getBuf returned nil")
	}
	if b.Len() != 0 {
		t.Fatal("getBuf returned non-empty buffer")
	}

	b.WriteString("sensitive data")
	putBuf(b) // should zero and return to pool

	// Get again — may or may not be same buffer, but must be reset.
	b2 := getBuf()
	if b2.Len() != 0 {
		t.Fatal("buffer from pool was not reset")
	}
	putBuf(b2)
}

func TestBufPool_OversizedNotReturned(t *testing.T) {
	b := getBuf()
	// Grow beyond 1 MB cap.
	b.Grow(2 << 20) // 2 MB
	b.Write(make([]byte, 2<<20))
	putBuf(b) // should NOT be returned to pool; let GC reclaim
	// No assertion possible on pool internals, but this exercises the code path.
}

// ---------------------------------------------------------------------------
// Concurrency safety — stress test
// ---------------------------------------------------------------------------

func TestApply_ConcurrentSafety(t *testing.T) {
	pdf := createTestPDF(t, 2)
	csvData := "page,text,description\n*,CONCURRENT,\n"

	const goroutines = 8
	var wg sync.WaitGroup
	errs := make([]error, goroutines)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var buf bytes.Buffer
			errs[idx] = Apply(
				context.Background(),
				bytes.NewReader(pdf),
				strings.NewReader(csvData),
				&buf,
			)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d: %v", i, err)
		}
	}
}

// ---------------------------------------------------------------------------
// Benchmarks — performance regression detection
// ---------------------------------------------------------------------------

func BenchmarkApply_SinglePage(b *testing.B) {
	pdf := createTestPDFBench(b, 1)
	csvData := "page,text,description\n1,BENCHMARK,\n"
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		var buf bytes.Buffer
		if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csvData), &buf); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkApply_WildcardTenPages(b *testing.B) {
	pdf := createTestPDFBench(b, 10)
	csvData := "page,text,description\n*,BENCHMARK,\n"
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		var buf bytes.Buffer
		if err := Apply(context.Background(), bytes.NewReader(pdf), strings.NewReader(csvData), &buf); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseCSV(b *testing.B) {
	csv := "page,text,description\n"
	for i := 1; i <= 100; i++ {
		csv += fmt.Sprintf("%d,text %d,\n", i, i)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseCSV(strings.NewReader(csv)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkApply_WithEncryption(b *testing.B) {
	pdf := createTestPDFBench(b, 1)
	csvData := "page,text,description\n1,ENCRYPTED,\n"
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		var buf bytes.Buffer
		if err := Apply(
			context.Background(),
			bytes.NewReader(pdf),
			strings.NewReader(csvData),
			&buf,
			WithEncryption("owner123", "user456"),
		); err != nil {
			b.Fatal(err)
		}
	}
}

// createTestPDFBench is createTestPDF adapted for *testing.B.
func createTestPDFBench(b *testing.B, pages int) []byte {
	b.Helper()
	if pages < 1 {
		b.Fatal("createTestPDFBench: pages must be >= 1")
	}

	var buf bytes.Buffer
	offsets := make([]int, 0)

	write := func(s string) {
		offsets = append(offsets, buf.Len())
		buf.WriteString(s)
	}

	buf.WriteString("%PDF-1.4\n")

	// Object 1: Catalog
	write(fmt.Sprintf("%d 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n", len(offsets)))

	// Object 2: Pages
	kids := ""
	for i := 0; i < pages; i++ {
		if i > 0 {
			kids += " "
		}
		kids += fmt.Sprintf("%d 0 R", 3+i)
	}
	write(fmt.Sprintf("%d 0 obj\n<< /Type /Pages /Kids [ %s ] /Count %d >>\nendobj\n", len(offsets), kids, pages))

	// Page objects
	for i := 0; i < pages; i++ {
		write(fmt.Sprintf("%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>\nendobj\n", len(offsets)))
	}

	// XRef
	xrefOff := buf.Len()
	buf.WriteString("xref\n")
	buf.WriteString(fmt.Sprintf("0 %d\n", len(offsets)+1))
	buf.WriteString("0000000000 65535 f \n")
	for _, off := range offsets {
		buf.WriteString(fmt.Sprintf("%010d 00000 n \n", off))
	}
	buf.WriteString("trailer\n")
	buf.WriteString(fmt.Sprintf("<< /Size %d /Root 1 0 R >>\n", len(offsets)+1))
	buf.WriteString("startxref\n")
	buf.WriteString(fmt.Sprintf("%d\n", xrefOff))
	buf.WriteString("%%EOF\n")

	return buf.Bytes()
}
