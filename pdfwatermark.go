// Package pdfwatermark applies text and image watermarks to PDF documents,
// driven by CSV instructions or programmatic API.
//
// It reads a PDF from an io.ReadSeeker, applies watermarks using pdfcpu, and
// writes the result to an io.Writer. The library provides pre-flight validation
// (structure check, encryption detection, existing watermark detection),
// post-watermark encryption, and configurable safety limits.
//
// # Concurrency
//
// The package-level functions Apply and ApplyImage are safe for concurrent use
// from multiple goroutines, provided each invocation operates on its own
// io.ReadSeeker, io.Reader, and io.Writer. Internal buffers are obtained from
// a sync.Pool (getBuf/putBuf) and are secure-zeroed before being returned.
//
// For dependency-injection and testing, use the Watermarker interface. The
// DefaultWatermarker type implements it with zero additional allocation.
//
// # CSV format (for text watermarks)
//
//	page,text,description
//	1,CONFIDENTIAL,"font:Helvetica, scale:1.0, opacity:0.3, rotation:45"
//	2,DRAFT,
//	3-5,INTERNAL,
//	*,REVIEW,
//
// The page column supports single pages (1), ranges (3-5), and wildcard (*).
// The description column is an optional pdfcpu watermark descriptor string.
// If omitted, a sensible default (diagonal, semi-transparent, gray) is used.
package pdfwatermark

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// ---------------------------------------------------------------------------
// Sentinel errors — use errors.Is to match in callers.
// ---------------------------------------------------------------------------

var (
	// Input validation errors.
	ErrNilPDFReader  = errors.New("pdfwatermark: PDF reader is nil")
	ErrNilCSVReader  = errors.New("pdfwatermark: CSV reader is nil")
	ErrNilWriter     = errors.New("pdfwatermark: writer is nil")
	ErrNilImageInput = errors.New("pdfwatermark: image reader is nil")

	// CSV errors.
	ErrEmptyCSV        = errors.New("pdfwatermark: CSV is empty")
	ErrCSVHeaderOnly   = errors.New("pdfwatermark: CSV has header but no data rows")
	ErrCSVInvalidHeader = errors.New("pdfwatermark: invalid CSV header")
	ErrCSVColumnCount  = errors.New("pdfwatermark: wrong number of CSV columns")
	ErrEmptyPageSpec   = errors.New("pdfwatermark: empty page spec")
	ErrEmptyText       = errors.New("pdfwatermark: empty watermark text")
	ErrTextTooLong     = errors.New("pdfwatermark: watermark text exceeds maximum length")
	ErrTooManyEntries  = errors.New("pdfwatermark: too many CSV entries")

	// Page spec errors.
	ErrInvalidPageSpec = errors.New("pdfwatermark: invalid page spec")
	ErrPageOutOfRange  = errors.New("pdfwatermark: page out of range")

	// PDF validation errors.
	ErrInvalidPDF         = errors.New("pdfwatermark: invalid PDF")
	ErrEncryptedPDF       = errors.New("pdfwatermark: PDF is encrypted or password-protected")
	ErrAlreadyWatermarked = errors.New("pdfwatermark: PDF already contains watermarks")

	// PII / sensitivity errors.
	ErrPIIDetected       = errors.New("pdfwatermark: PII detected in watermark text")
	ErrSensitivityPolicy = errors.New("pdfwatermark: sensitivity policy violation")
)

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

const (
	// DefaultMaxTextLength is the maximum watermark text length (in bytes).
	DefaultMaxTextLength = 1000

	// DefaultMaxEntries is the maximum number of CSV data rows.
	DefaultMaxEntries = 10000

	// Version is the semantic version of this library.
	Version = "2.0.0"

	defaultDesc = "font:Helvetica, scale:1.0, opacity:0.3, rotation:45, color:0.5 0.5 0.5"
)

// ---------------------------------------------------------------------------
// Buffer pool — reduces GC pressure on repeated Apply calls.
// ---------------------------------------------------------------------------

var bufPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

// getBuf retrieves a zeroed buffer from the pool.
func getBuf() *bytes.Buffer {
	b := bufPool.Get().(*bytes.Buffer)
	b.Reset()
	return b
}

// putBuf secure-zeros the buffer content and returns it to the pool.
func putBuf(b *bytes.Buffer) {
	if b == nil {
		return
	}
	secureZero(b.Bytes())
	b.Reset()
	// Cap large buffers at 1MB to avoid retaining huge allocations.
	if b.Cap() <= 1<<20 {
		bufPool.Put(b)
	}
	// else: let GC reclaim oversized buffers.
}

// ---------------------------------------------------------------------------
// Watermarker interface — decouples callers from the concrete implementation
// and enables mocking in enterprise test suites.
// ---------------------------------------------------------------------------

// Watermarker is the primary abstraction for applying watermarks.
// Implementations must be safe for concurrent use from multiple goroutines
// when each call operates on independent readers/writers.
type Watermarker interface {
	// Apply applies text watermarks driven by CSV instructions.
	Apply(ctx context.Context, pdfReader io.ReadSeeker, csvReader io.Reader, w io.Writer, opts ...Option) error

	// ApplyImage applies an image watermark to selected pages.
	ApplyImage(ctx context.Context, pdfReader io.ReadSeeker, imageReader io.Reader, pages string, desc string, w io.Writer, opts ...Option) error
}

// Ensure DefaultWatermarker implements Watermarker at compile time.
var _ Watermarker = (*DefaultWatermarker)(nil)

// DefaultWatermarker is the production Watermarker backed by pdfcpu.
// It is safe for concurrent use: each method call is independent and
// uses pooled buffers internally. The zero value is ready to use.
type DefaultWatermarker struct{}

// Apply delegates to the package-level Apply function.
func (DefaultWatermarker) Apply(ctx context.Context, pdfReader io.ReadSeeker, csvReader io.Reader, w io.Writer, opts ...Option) error {
	return Apply(ctx, pdfReader, csvReader, w, opts...)
}

// ApplyImage delegates to the package-level ApplyImage function.
func (DefaultWatermarker) ApplyImage(ctx context.Context, pdfReader io.ReadSeeker, imageReader io.Reader, pages string, desc string, w io.Writer, opts ...Option) error {
	return ApplyImage(ctx, pdfReader, imageReader, pages, desc, w, opts...)
}

// ---------------------------------------------------------------------------
// Sensitivity classification
// ---------------------------------------------------------------------------

// SensitivityLevel classifies the confidentiality of watermarked content.
type SensitivityLevel int

const (
	// SensitivityUnset means no classification was provided.
	SensitivityUnset SensitivityLevel = iota
	// SensitivityPublic — content is intended for public distribution.
	SensitivityPublic
	// SensitivityInternal — content is for internal use only.
	SensitivityInternal
	// SensitivityConfidential — content contains confidential business data.
	SensitivityConfidential
	// SensitivityRestricted — content contains highly restricted/regulated data.
	SensitivityRestricted
)

// String returns the human-readable sensitivity label.
func (s SensitivityLevel) String() string {
	switch s {
	case SensitivityPublic:
		return "PUBLIC"
	case SensitivityInternal:
		return "INTERNAL"
	case SensitivityConfidential:
		return "CONFIDENTIAL"
	case SensitivityRestricted:
		return "RESTRICTED"
	default:
		return "UNSET"
	}
}

// ---------------------------------------------------------------------------
// PII detection
// ---------------------------------------------------------------------------

// PIIPattern defines a named regex pattern for detecting personally
// identifiable information (PII) in watermark text.
type PIIPattern struct {
	Name    string         // human-readable label (e.g. "SSN", "CreditCard")
	Pattern *regexp.Regexp // compiled regular expression
}

// DefaultPIIPatterns returns the built-in set of PII detection patterns.
// These cover common North American and international PII formats.
func DefaultPIIPatterns() []PIIPattern {
	return []PIIPattern{
		{Name: "SSN", Pattern: regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)},
		{Name: "CreditCard", Pattern: regexp.MustCompile(`\b(?:\d{4}[\s-]?){3}\d{4}\b`)},
		{Name: "Email", Pattern: regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)},
		{Name: "PhoneUS", Pattern: regexp.MustCompile(`\b(?:\+?1[\s.-]?)?\(?\d{3}\)?[\s.-]?\d{3}[\s.-]?\d{4}\b`)},
		{Name: "IPAddress", Pattern: regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)},
	}
}

// ---------------------------------------------------------------------------
// Audit trail
// ---------------------------------------------------------------------------

// AuditEvent records metadata about a watermark application operation.
// It is passed to the AuditFunc callback after a successful Apply or ApplyImage.
type AuditEvent struct {
	Timestamp        time.Time        // when the operation completed
	OperationType    string           // "text" or "image"
	EntryCount       int              // number of watermark entries applied
	PageCount        int              // total pages in the PDF
	Sensitivity      SensitivityLevel // classification label
	EncryptedOutput  bool             // whether output was encrypted
	PIICheckPerformed bool            // whether PII scan was executed
	PIICheckPassed   bool             // true if scan ran and found no PII
}

// AuditFunc is a callback invoked after a successful watermark operation.
// Implementations should not block or panic. The library does not retry
// on callback errors — a non-nil return prevents the Apply from succeeding.
type AuditFunc func(event AuditEvent) error

// ---------------------------------------------------------------------------
// PDF metadata
// ---------------------------------------------------------------------------

// Metadata defines PDF document properties injected into the output.
// Fields map to the standard PDF Info dictionary.
type Metadata struct {
	Author    string // document author
	Title     string // document title
	Subject   string // document subject
	Copyright string // copyright notice (stored as custom property)
	Producer  string // producing application (defaults to "pdfwatermark")
}

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

// Entry represents a single row from the CSV input.
type Entry struct {
	PageSpec string // "1", "2-5", or "*"
	Text     string // watermark text
	Desc     string // optional pdfcpu descriptor (font, scale, opacity, etc.)
}

// Options controls watermark behaviour.
type Options struct {
	OnTop       bool   // true = stamp (foreground), false = watermark (background)
	DefaultDesc string // pdfcpu descriptor used when CSV row has no description

	// Safety limits (0 = no limit).
	MaxTextLength int // max bytes per watermark text
	MaxEntries    int // max CSV data rows

	// Input PDF handling.
	Password                string // password for encrypted input PDFs
	ValidateInput           bool   // validate PDF structure before processing
	AllowAlreadyWatermarked bool   // allow PDFs that already have watermarks

	// Output security.
	EncryptOutput bool   // encrypt the output PDF
	OwnerPassword string // owner password for output encryption
	UserPassword  string // user password for output encryption

	// PII / sensitivity protection.
	PIIDetection   bool           // scan watermark text for PII patterns
	PIIPatterns    []PIIPattern   // patterns to use (nil = DefaultPIIPatterns)
	Sensitivity    SensitivityLevel // classification label for this operation

	// Audit.
	AuditCallback AuditFunc // called after successful watermark application

	// PDF metadata.
	Metadata *Metadata // copyright, author, etc. injected into output PDF
}

// Option is a functional option for Apply.
type Option func(*Options)

// DefaultOptions returns sensible defaults.
func DefaultOptions() Options {
	return Options{
		OnTop:                   true,
		DefaultDesc:             defaultDesc,
		MaxTextLength:           DefaultMaxTextLength,
		MaxEntries:              DefaultMaxEntries,
		ValidateInput:           true,
		AllowAlreadyWatermarked: true,
	}
}

// ---------------------------------------------------------------------------
// Functional options
// ---------------------------------------------------------------------------

// WithOnTop sets whether the watermark renders on top (stamp) or behind (watermark).
func WithOnTop(v bool) Option { return func(o *Options) { o.OnTop = v } }

// WithDefaultDesc overrides the default pdfcpu descriptor for rows without one.
func WithDefaultDesc(d string) Option { return func(o *Options) { o.DefaultDesc = d } }

// WithMaxTextLength sets the maximum allowed watermark text length in bytes.
// Zero disables the limit.
func WithMaxTextLength(n int) Option { return func(o *Options) { o.MaxTextLength = n } }

// WithMaxEntries sets the maximum allowed CSV data rows. Zero disables the limit.
func WithMaxEntries(n int) Option { return func(o *Options) { o.MaxEntries = n } }

// WithPassword sets the password for reading encrypted input PDFs.
func WithPassword(pw string) Option { return func(o *Options) { o.Password = pw } }

// WithValidation controls whether the input PDF is validated before processing.
func WithValidation(v bool) Option { return func(o *Options) { o.ValidateInput = v } }

// WithAllowAlreadyWatermarked controls whether PDFs that already contain
// watermarks are accepted. When false, Apply returns ErrAlreadyWatermarked.
func WithAllowAlreadyWatermarked(v bool) Option {
	return func(o *Options) { o.AllowAlreadyWatermarked = v }
}

// WithEncryption enables AES encryption on the output PDF with the given
// owner and user passwords.
func WithEncryption(ownerPW, userPW string) Option {
	return func(o *Options) {
		o.EncryptOutput = true
		o.OwnerPassword = ownerPW
		o.UserPassword = userPW
	}
}

// WithPIIDetection enables scanning watermark text against PII patterns.
// If PII is detected, Apply returns ErrPIIDetected.
// Uses DefaultPIIPatterns() unless custom patterns are provided via WithPIIPatterns.
func WithPIIDetection(v bool) Option { return func(o *Options) { o.PIIDetection = v } }

// WithPIIPatterns sets custom PII detection patterns. Implies PIIDetection=true.
func WithPIIPatterns(patterns []PIIPattern) Option {
	return func(o *Options) {
		o.PIIDetection = true
		o.PIIPatterns = patterns
	}
}

// WithSensitivity sets the content classification label. This is recorded in
// audit events and optionally embedded in PDF metadata.
func WithSensitivity(level SensitivityLevel) Option {
	return func(o *Options) { o.Sensitivity = level }
}

// WithAuditCallback registers a function called after each successful
// watermark operation. The callback receives an AuditEvent with operation
// details. A non-nil error from the callback causes Apply to fail.
func WithAuditCallback(fn AuditFunc) Option {
	return func(o *Options) { o.AuditCallback = fn }
}

// WithMetadata sets PDF document properties (author, title, copyright, etc.)
// that are injected into the output PDF as standard Info dictionary entries
// and custom properties.
func WithMetadata(m *Metadata) Option { return func(o *Options) { o.Metadata = m } }

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

// enforceSensitivityPolicy ensures that security controls required by the
// document's sensitivity classification are actually configured. Without
// this, sensitivity is just a cosmetic label — the BIG loophole.
//
// Policy matrix (per ISO 27001 / NIST 800-60 guidance):
//
//	Public      — no mandatory controls
//	Internal    — AuditCallback required
//	Confidential— AuditCallback + PIIDetection required
//	Restricted  — AuditCallback + PIIDetection + EncryptOutput required
func enforceSensitivityPolicy(o *Options) error {
	switch o.Sensitivity {
	case SensitivityRestricted:
		if !o.EncryptOutput {
			return fmt.Errorf("%w: RESTRICTED documents require encryption (use WithEncryption)",
				ErrSensitivityPolicy)
		}
		if o.OwnerPassword == "" && o.UserPassword == "" {
			return fmt.Errorf("%w: RESTRICTED encryption requires a non-empty password",
				ErrSensitivityPolicy)
		}
		fallthrough
	case SensitivityConfidential:
		if !o.PIIDetection {
			return fmt.Errorf("%w: %s documents require PII detection (use WithPIIDetection)",
				ErrSensitivityPolicy, o.Sensitivity)
		}
		fallthrough
	case SensitivityInternal:
		if o.AuditCallback == nil {
			return fmt.Errorf("%w: %s documents require an audit callback (use WithAuditCallback)",
				ErrSensitivityPolicy, o.Sensitivity)
		}
	}
	return nil
}

// newConfig builds a pdfcpu configuration, injecting the password if set.
func newConfig(o *Options) *model.Configuration {
	conf := model.NewDefaultConfiguration()
	if o.Password != "" {
		conf.UserPW = o.Password
		conf.OwnerPW = o.Password
	}
	return conf
}

// checkCtx returns an error if the context is done.
func checkCtx(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

// truncateForLog returns a redacted version of s for safe error messages.
// It avoids leaking sensitive watermark text into logs.
func truncateForLog(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…[redacted]"
}

// isEncryptionError heuristically detects encryption-related pdfcpu errors.
func isEncryptionError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "encrypt") ||
		strings.Contains(msg, "password") ||
		strings.Contains(msg, "decrypt")
}

// seekStart resets rs to the beginning and returns an error if seeking fails.
func seekStart(rs io.ReadSeeker) error {
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("pdfwatermark: seeking PDF reader: %w", err)
	}
	return nil
}

// validatePDF performs pre-flight checks on the input PDF.
func validatePDF(rs io.ReadSeeker, o *Options) error {
	conf := newConfig(o)

	// Structural validation.
	if o.ValidateInput {
		if err := api.Validate(rs, conf); err != nil {
			if isEncryptionError(err) {
				return fmt.Errorf("%w: %v", ErrEncryptedPDF, err)
			}
			return fmt.Errorf("%w: %v", ErrInvalidPDF, err)
		}
		if err := seekStart(rs); err != nil {
			return err
		}
	}

	// Existing watermark detection.
	if !o.AllowAlreadyWatermarked {
		has, err := api.HasWatermarks(rs, conf)
		if err == nil && has {
			return ErrAlreadyWatermarked
		}
		// If HasWatermarks errors, we continue — don't fail the whole
		// operation just because detection was inconclusive.
		if err := seekStart(rs); err != nil {
			return err
		}
	}

	return nil
}

// wmCacheKey identifies a unique watermark configuration.
type wmCacheKey struct {
	text  string
	desc  string
	onTop bool
}

// encryptAndWrite encrypts the watermarked PDF from buf and writes it to w.
func encryptAndWrite(buf *bytes.Buffer, w io.Writer, o *Options) error {
	encConf := model.NewDefaultConfiguration()
	encConf.OwnerPW = o.OwnerPassword
	encConf.UserPW = o.UserPassword
	if err := api.Encrypt(bytes.NewReader(buf.Bytes()), w, encConf); err != nil {
		return fmt.Errorf("pdfwatermark: encrypting output: %w", err)
	}
	return nil
}

// secureZero overwrites a byte slice with zeros to reduce the time sensitive
// data (watermark text, passwords) lingers in process memory.
// NOTE: Go's garbage collector may still retain copies; this is best-effort.
func secureZero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// scanPII checks all entries against PII patterns and returns ErrPIIDetected
// with details if any match is found. The error message intentionally does
// NOT include the matched value to avoid leaking PII into logs.
func scanPII(entries []Entry, patterns []PIIPattern) error {
	if len(patterns) == 0 {
		patterns = DefaultPIIPatterns()
	}
	for i, e := range entries {
		for _, p := range patterns {
			if p.Pattern.MatchString(e.Text) {
				return fmt.Errorf("%w: row %d matches %q pattern",
					ErrPIIDetected, i+2, p.Name) // +2: 1-based + header
			}
		}
	}
	return nil
}

// injectMetadata writes PDF properties (author, title, copyright, sensitivity)
// into the output PDF. It reads from src, injects metadata, and writes to w.
// If metadata is nil and sensitivity is unset, it's a no-op that copies src→w.
func injectMetadata(src *bytes.Buffer, w io.Writer, o *Options) error {
	props := make(map[string]string)

	if o.Metadata != nil {
		if o.Metadata.Author != "" {
			props["Author"] = o.Metadata.Author
		}
		if o.Metadata.Title != "" {
			props["Title"] = o.Metadata.Title
		}
		if o.Metadata.Subject != "" {
			props["Subject"] = o.Metadata.Subject
		}
		if o.Metadata.Copyright != "" {
			props["Copyright"] = o.Metadata.Copyright
		}
		producer := o.Metadata.Producer
		if producer == "" {
			producer = "pdfwatermark"
		}
		props["Producer"] = producer
	}

	// Embed sensitivity classification as a custom property.
	if o.Sensitivity != SensitivityUnset {
		props["Sensitivity"] = o.Sensitivity.String()
	}

	if len(props) == 0 {
		// Nothing to inject — pass through.
		_, err := io.Copy(w, src)
		return err
	}

	conf := newConfig(o)
	if err := api.AddProperties(bytes.NewReader(src.Bytes()), w, props, conf); err != nil {
		return fmt.Errorf("pdfwatermark: injecting metadata: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// CSV parsing
// ---------------------------------------------------------------------------

// ParseCSV reads the CSV from r and returns validated entries.
// The CSV must have a header row: page,text,description
func ParseCSV(r io.Reader) ([]Entry, error) {
	cr := csv.NewReader(r)
	cr.TrimLeadingSpace = true
	cr.FieldsPerRecord = -1 // allow variable; we validate ourselves

	records, err := cr.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("pdfwatermark: reading CSV: %w", err)
	}
	if len(records) == 0 {
		return nil, ErrEmptyCSV
	}

	// Validate header names.
	hdr := records[0]
	if len(hdr) < 3 {
		return nil, fmt.Errorf("%w: got %d columns, want 3 (page,text,description)",
			ErrCSVInvalidHeader, len(hdr))
	}
	expected := [3]string{"page", "text", "description"}
	for i, want := range expected {
		got := strings.ToLower(strings.TrimSpace(hdr[i]))
		if got != want {
			return nil, fmt.Errorf("%w: column %d is %q, want %q",
				ErrCSVInvalidHeader, i+1, hdr[i], want)
		}
	}

	data := records[1:]
	if len(data) == 0 {
		return nil, ErrCSVHeaderOnly
	}

	entries := make([]Entry, 0, len(data))
	for i, row := range data {
		if len(row) < 3 {
			return nil, fmt.Errorf("%w: row %d has %d columns, want 3",
				ErrCSVColumnCount, i+2, len(row))
		}
		page := strings.TrimSpace(row[0])
		text := strings.TrimSpace(row[1])
		desc := strings.TrimSpace(row[2])

		if page == "" {
			return nil, fmt.Errorf("%w: row %d", ErrEmptyPageSpec, i+2)
		}
		if text == "" {
			return nil, fmt.Errorf("%w: row %d", ErrEmptyText, i+2)
		}
		entries = append(entries, Entry{PageSpec: page, Text: text, Desc: desc})
	}
	return entries, nil
}

// ---------------------------------------------------------------------------
// Page spec resolution
// ---------------------------------------------------------------------------

// ResolvePages expands a page spec into concrete 1-based page numbers.
// Supported formats: "3", "2-5", "*".
func ResolvePages(spec string, totalPages int) ([]int, error) {
	spec = strings.TrimSpace(spec)

	if spec == "*" {
		pages := make([]int, totalPages)
		for i := range pages {
			pages[i] = i + 1
		}
		return pages, nil
	}

	if idx := strings.Index(spec, "-"); idx >= 0 {
		startStr := spec[:idx]
		endStr := spec[idx+1:]
		start, err := strconv.Atoi(startStr)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid range start %q: %v",
				ErrInvalidPageSpec, startStr, err)
		}
		end, err := strconv.Atoi(endStr)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid range end %q: %v",
				ErrInvalidPageSpec, endStr, err)
		}
		if start < 1 {
			return nil, fmt.Errorf("%w: range start %d must be >= 1",
				ErrPageOutOfRange, start)
		}
		if end > totalPages {
			return nil, fmt.Errorf("%w: range end %d exceeds total pages %d",
				ErrPageOutOfRange, end, totalPages)
		}
		if start > end {
			return nil, fmt.Errorf("%w: invalid range %d-%d (start > end)",
				ErrInvalidPageSpec, start, end)
		}
		pages := make([]int, 0, end-start+1)
		for p := start; p <= end; p++ {
			pages = append(pages, p)
		}
		return pages, nil
	}

	// Single page.
	p, err := strconv.Atoi(spec)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %v", ErrInvalidPageSpec, spec, err)
	}
	if p < 1 {
		return nil, fmt.Errorf("%w: page %d must be >= 1", ErrPageOutOfRange, p)
	}
	if p > totalPages {
		return nil, fmt.Errorf("%w: page %d exceeds total pages %d",
			ErrPageOutOfRange, p, totalPages)
	}
	return []int{p}, nil
}

// ---------------------------------------------------------------------------
// PageCount
// ---------------------------------------------------------------------------

// PageCount returns the number of pages in the PDF read from rs.
func PageCount(rs io.ReadSeeker) (int, error) {
	conf := model.NewDefaultConfiguration()
	return api.PageCount(rs, conf)
}

// ---------------------------------------------------------------------------
// Apply
// ---------------------------------------------------------------------------

// Apply reads a PDF template from pdfReader, parses watermark instructions from
// csvReader, applies the watermarks, and writes the result to w.
//
// ctx controls cancellation and timeouts.
// pdfReader must be an io.ReadSeeker (e.g. *bytes.Reader, *os.File).
// w receives the watermarked (and optionally encrypted) PDF output.
// The caller owns the lifecycle of w — Apply writes to it but does not close it.
//
// Pre-flight checks (configurable via options):
//   - PDF structural validation
//   - Encryption detection
//   - Existing watermark detection
//
// Post-processing (configurable via options):
//   - AES encryption with owner/user passwords
func Apply(ctx context.Context, pdfReader io.ReadSeeker, csvReader io.Reader, w io.Writer, opts ...Option) error {
	if ctx == nil {
		ctx = context.Background()
	}

	// Validate inputs.
	if pdfReader == nil {
		return ErrNilPDFReader
	}
	if csvReader == nil {
		return ErrNilCSVReader
	}
	if w == nil {
		return ErrNilWriter
	}

	// Merge options.
	o := DefaultOptions()
	for _, fn := range opts {
		fn(&o)
	}

	// Enforce sensitivity policy BEFORE any work is done.
	if err := enforceSensitivityPolicy(&o); err != nil {
		return err
	}

	// Check context before work.
	if err := checkCtx(ctx); err != nil {
		return err
	}

	// Pre-flight PDF validation.
	if err := validatePDF(pdfReader, &o); err != nil {
		return err
	}

	// Parse CSV.
	entries, err := ParseCSV(csvReader)
	if err != nil {
		return err
	}

	// Enforce entry count limit.
	if o.MaxEntries > 0 && len(entries) > o.MaxEntries {
		return fmt.Errorf("%w: got %d, max %d",
			ErrTooManyEntries, len(entries), o.MaxEntries)
	}

	// Enforce text length limits.
	if o.MaxTextLength > 0 {
		for i, e := range entries {
			if len(e.Text) > o.MaxTextLength {
				return fmt.Errorf("%w: row %d has %d bytes, max %d",
					ErrTextTooLong, i+2, len(e.Text), o.MaxTextLength)
			}
		}
	}

	// PII detection — scan watermark text for sensitive data patterns.
	piiChecked := false
	piiPassed := false
	if o.PIIDetection {
		piiChecked = true
		if err := scanPII(entries, o.PIIPatterns); err != nil {
			return err
		}
		piiPassed = true
	}

	if err := checkCtx(ctx); err != nil {
		return err
	}

	// Get page count from the PDF.
	conf := newConfig(&o)
	total, err := api.PageCount(pdfReader, conf)
	if err != nil {
		if isEncryptionError(err) {
			return fmt.Errorf("%w: %v", ErrEncryptedPDF, err)
		}
		return fmt.Errorf("pdfwatermark: reading page count: %w", err)
	}

	// Seek back to start after PageCount consumed the reader.
	if err := seekStart(pdfReader); err != nil {
		return err
	}

	// Build the per-page watermark slice map with caching.
	wmMap := make(map[int][]*model.Watermark)
	wmCache := make(map[wmCacheKey]*model.Watermark)

	for _, e := range entries {
		pages, err := ResolvePages(e.PageSpec, total)
		if err != nil {
			return err
		}
		desc := e.Desc
		if desc == "" {
			desc = o.DefaultDesc
		}

		key := wmCacheKey{text: e.Text, desc: desc, onTop: o.OnTop}
		wm, cached := wmCache[key]
		if !cached {
			wm, err = api.TextWatermark(e.Text, desc, o.OnTop, false, types.POINTS)
			if err != nil {
				return fmt.Errorf("pdfwatermark: creating watermark (%s): %w",
					truncateForLog(e.Text, 20), err)
			}
			wmCache[key] = wm
		}
		for _, p := range pages {
			wmMap[p] = append(wmMap[p], wm)
		}
	}

	if err := checkCtx(ctx); err != nil {
		return err
	}

	// Apply watermarks.
	//
	// Architecture: ALL paths now buffer output internally so that:
	//  1. The audit callback can succeed BEFORE bytes reach the caller's writer.
	//  2. secureZero always runs on our buffer regardless of post-processing path.
	//  3. Partial writes never escape on error.
	//
	// IMPORTANT: no "defer putBuf" — see earlier comment on eager evaluation.
	buf := getBuf()

	if err := api.AddWatermarksSliceMap(pdfReader, buf, wmMap, conf); err != nil {
		putBuf(buf)
		return fmt.Errorf("pdfwatermark: applying watermarks: %w", err)
	}

	// Inject metadata / copyright / sensitivity classification.
	if o.Metadata != nil || o.Sensitivity != SensitivityUnset {
		metaBuf := getBuf()
		if err := injectMetadata(buf, metaBuf, &o); err != nil {
			putBuf(metaBuf)
			putBuf(buf)
			return err
		}
		putBuf(buf)
		buf = metaBuf
	}

	// Encrypt into a second buffer (keeps buf available for secure-zero).
	if o.EncryptOutput {
		encBuf := getBuf()
		if err := encryptAndWrite(buf, encBuf, &o); err != nil {
			putBuf(encBuf)
			putBuf(buf)
			return err
		}
		putBuf(buf)
		buf = encBuf
	}

	// Audit callback — BEFORE releasing output to the caller's writer.
	// This guarantees that if audit fails, no un-audited classified
	// document escapes to an HTTP response, file, or network stream.
	if o.AuditCallback != nil {
		event := AuditEvent{
			Timestamp:         time.Now().UTC(),
			OperationType:     "text",
			EntryCount:        len(entries),
			PageCount:         total,
			Sensitivity:       o.Sensitivity,
			EncryptedOutput:   o.EncryptOutput,
			PIICheckPerformed: piiChecked,
			PIICheckPassed:    piiPassed,
		}
		if err := o.AuditCallback(event); err != nil {
			putBuf(buf)
			return fmt.Errorf("pdfwatermark: audit callback: %w", err)
		}
	}

	// Release output to caller's writer only after all checks pass.
	_, err = io.Copy(w, buf)
	putBuf(buf)
	if err != nil {
		return fmt.Errorf("pdfwatermark: writing output: %w", err)
	}

	return nil
}

// ---------------------------------------------------------------------------
// ApplyImage
// ---------------------------------------------------------------------------

// ApplyImage applies an image watermark to specific pages of a PDF.
//
// imageReader provides the image data (JPEG, PNG, TIFF, etc.).
// pages uses the same format as CSV page specs: "1", "2-5", or "*".
// desc is an optional pdfcpu descriptor for positioning and styling
// (e.g. "scale:0.3 rel, opacity:0.5, pos:tr"). If empty, a default is used.
func ApplyImage(ctx context.Context, pdfReader io.ReadSeeker, imageReader io.Reader, pages string, desc string, w io.Writer, opts ...Option) error {
	if ctx == nil {
		ctx = context.Background()
	}

	// Validate inputs.
	if pdfReader == nil {
		return ErrNilPDFReader
	}
	if imageReader == nil {
		return ErrNilImageInput
	}
	if w == nil {
		return ErrNilWriter
	}
	pages = strings.TrimSpace(pages)
	if pages == "" {
		return ErrEmptyPageSpec
	}

	// Merge options.
	o := DefaultOptions()
	for _, fn := range opts {
		fn(&o)
	}

	// Enforce sensitivity policy BEFORE any work is done.
	if err := enforceSensitivityPolicy(&o); err != nil {
		return err
	}

	if err := checkCtx(ctx); err != nil {
		return err
	}

	// Pre-flight PDF validation.
	if err := validatePDF(pdfReader, &o); err != nil {
		return err
	}

	// Get page count for spec validation.
	conf := newConfig(&o)
	total, err := api.PageCount(pdfReader, conf)
	if err != nil {
		if isEncryptionError(err) {
			return fmt.Errorf("%w: %v", ErrEncryptedPDF, err)
		}
		return fmt.Errorf("pdfwatermark: reading page count: %w", err)
	}
	if err := seekStart(pdfReader); err != nil {
		return err
	}

	// Validate page spec.
	if _, err := ResolvePages(pages, total); err != nil {
		return err
	}

	// Default image descriptor.
	if desc == "" {
		desc = "scale:0.5 rel, opacity:0.3"
	}

	wm, err := api.ImageWatermarkForReader(imageReader, desc, o.OnTop, false, types.POINTS)
	if err != nil {
		return fmt.Errorf("pdfwatermark: creating image watermark: %w", err)
	}

	// Convert page spec to pdfcpu's selectedPages format.
	var selectedPages []string
	if pages != "*" {
		selectedPages = []string{pages}
	}
	// nil selectedPages = all pages in pdfcpu.

	if err := checkCtx(ctx); err != nil {
		return err
	}

	// Apply image watermark — always buffer, audit before write.
	buf := getBuf()

	if err := api.AddWatermarks(pdfReader, buf, selectedPages, wm, conf); err != nil {
		putBuf(buf)
		return fmt.Errorf("pdfwatermark: applying image watermark: %w", err)
	}

	// Inject metadata / copyright / sensitivity classification.
	if o.Metadata != nil || o.Sensitivity != SensitivityUnset {
		metaBuf := getBuf()
		if err := injectMetadata(buf, metaBuf, &o); err != nil {
			putBuf(metaBuf)
			putBuf(buf)
			return err
		}
		putBuf(buf)
		buf = metaBuf
	}

	if o.EncryptOutput {
		encBuf := getBuf()
		if err := encryptAndWrite(buf, encBuf, &o); err != nil {
			putBuf(encBuf)
			putBuf(buf)
			return err
		}
		putBuf(buf)
		buf = encBuf
	}

	// Audit callback — BEFORE releasing output.
	if o.AuditCallback != nil {
		event := AuditEvent{
			Timestamp:       time.Now().UTC(),
			OperationType:   "image",
			EntryCount:      1,
			PageCount:       total,
			Sensitivity:     o.Sensitivity,
			EncryptedOutput: o.EncryptOutput,
		}
		if err := o.AuditCallback(event); err != nil {
			putBuf(buf)
			return fmt.Errorf("pdfwatermark: audit callback: %w", err)
		}
	}

	// Release output to caller's writer only after all checks pass.
	_, err = io.Copy(w, buf)
	putBuf(buf)
	if err != nil {
		return fmt.Errorf("pdfwatermark: writing output: %w", err)
	}

	return nil
}
