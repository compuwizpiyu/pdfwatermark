# pdfwatermark

A Go library for applying text watermarks to PDF documents, driven by CSV instructions. Built on top of [pdfcpu](https://github.com/pdfcpu/pdfcpu).

## Features

- **CSV-driven watermarking** — define watermark text, target pages, and styling in a simple CSV file
- **Flexible page targeting** — single pages (`1`), ranges (`2-5`), or all pages (`*`)
- **Multiple watermarks per page** — overlay several watermarks on the same page
- **Customizable styling** — font, size, opacity, rotation, color, and position via pdfcpu descriptor strings
- **Stamp or watermark mode** — render text on top of content (stamp) or behind it (watermark)
- **Stream-oriented API** — reads from `io.ReadSeeker`, writes to `io.WriteCloser`
- **Functional options** — clean, extensible configuration pattern
- **96.2% test coverage** across 42 tests

## Installation

```bash
go get github.com/abhikarode/pdfwatermark
```

## Quick Start

```go
package main

import (
    "bytes"
    "os"
    "strings"

    "github.com/abhikarode/pdfwatermark"
)

func main() {
    // Open your PDF template
    pdfFile, _ := os.Open("report.pdf")
    defer pdfFile.Close()

    // Define watermarks in CSV format
    csv := `page,text,description
*,CONFIDENTIAL,"font:Helvetica, scale:1.0, opacity:0.3, rotation:45"
1,DRAFT,"font:Courier, scale:0.5, opacity:0.2, rotation:0, pos:bc"
`

    // Apply watermarks
    out, _ := os.Create("report_watermarked.pdf")
    defer out.Close()

    err := pdfwatermark.Apply(pdfFile, strings.NewReader(csv), out)
    if err != nil {
        panic(err)
    }
}
```

## CSV Format

The watermark CSV has three columns:

| Column | Required | Description |
|--------|----------|-------------|
| `page` | Yes | Target pages: `1` (single), `2-5` (range), or `*` (all pages) |
| `text` | Yes | The watermark text to render |
| `description` | No | [pdfcpu watermark descriptor](#watermark-descriptors) for styling |

### Example CSV

```csv
page,text,description
*,Abhi GMG,"font:Helvetica, scale:1.2, opacity:0.35, rotation:45, color:0.3 0.3 0.7"
1,SALES ORDER SUMMARY,"font:Helvetica, scale:0.5, opacity:0.3, rotation:0, pos:bc"
2-4,INTERNAL USE ONLY,"font:Courier, scale:0.4, opacity:0.2, rotation:0, pos:tr"
5,CONFIDENTIAL,"font:Helvetica, scale:0.3, opacity:0.3, rotation:0, pos:bc"
```

### Watermark Descriptors

The `description` column accepts pdfcpu watermark descriptor key-value pairs:

| Key | Example | Description |
|-----|---------|-------------|
| `font` | `font:Helvetica` | Font name (Helvetica, Courier, Times-Roman, etc.) |
| `scale` | `scale:1.0` | Text scale factor (0.0 to 1.0 relative, or absolute) |
| `opacity` | `opacity:0.3` | Transparency (0.0 = invisible, 1.0 = fully opaque) |
| `rotation` | `rotation:45` | Rotation angle in degrees |
| `color` | `color:0.5 0.5 0.5` | RGB color values (0.0–1.0 each) |
| `pos` | `pos:bc` | Position anchor: `tl`, `tc`, `tr`, `l`, `c`, `r`, `bl`, `bc`, `br` |

If `description` is empty, the default is used: `font:Helvetica, scale:1.0, opacity:0.3, rotation:45, color:0.5 0.5 0.5`

## API Reference

### Apply

```go
func Apply(pdfReader io.ReadSeeker, csvReader io.Reader, w io.WriteCloser, opts ...Option) error
```

The main entry point. Reads a PDF template, parses watermark instructions from CSV, applies watermarks, and writes the result.

- `pdfReader` — PDF source (`*os.File`, `*bytes.Reader`, etc.)
- `csvReader` — watermark CSV instructions
- `w` — output destination (caller owns lifecycle, Apply does not close it)
- `opts` — functional options

### Options

```go
// Render watermarks on top of content (stamp) or behind it (watermark)
pdfwatermark.WithOnTop(true)   // default: true
pdfwatermark.WithOnTop(false)  // background watermark

// Override the default descriptor for CSV rows with empty description
pdfwatermark.WithDefaultDesc("font:Courier, scale:1.5, opacity:0.4")
```

### Helper Functions

```go
// Parse CSV independently
entries, err := pdfwatermark.ParseCSV(reader)

// Resolve page specs to concrete page numbers
pages, err := pdfwatermark.ResolvePages("2-5", totalPages)

// Get page count from a PDF
count, err := pdfwatermark.PageCount(readSeeker)
```

## Demo: Sales Order Pipeline

The included demo shows a realistic end-to-end pipeline:

```
sales_orders_data.csv → Generate PDF report → Apply "Abhi GMG" watermarks → Output PDF
```

### Run the demo

```bash
go run ./cmd/demo/
```

This produces:

| File | Description |
|------|-------------|
| `sales_orders_data.csv` | Source data — 3 sales orders with line items |
| `sales_orders_template.pdf` | Generated PDF report (4 pages: summary + 3 order details) |
| `watermark_instructions.csv` | Watermark CSV — "Abhi GMG" on all pages + "CONFIDENTIAL" on last page |
| `sales_orders_watermarked.pdf` | Final output with watermarks applied |

### Sample input: `sales_orders_data.csv`

```csv
order_id,customer,contact,order_date,amount,status,qty,item,unit_price,line_total
SO-1001,TechStart Inc.,Jane Smith,2026-01-15,$12500.00,Shipped,5,Widget Pro X100,$1200.00,$6000.00
SO-1001,TechStart Inc.,Jane Smith,2026-01-15,$12500.00,Shipped,10,Connector Cable 2m,$150.00,$1500.00
SO-1001,TechStart Inc.,Jane Smith,2026-01-15,$12500.00,Shipped,2,Power Supply PS-500,$2500.00,$5000.00
SO-1002,DataFlow Systems,Mike Chen,2026-02-03,$19750.00,Processing,20,Sensor Module SM-200,$450.00,$9000.00
SO-1002,DataFlow Systems,Mike Chen,2026-02-03,$19750.00,Processing,5,Gateway Hub GH-Pro,$1350.00,$6750.00
SO-1002,DataFlow Systems,Mike Chen,2026-02-03,$19750.00,Processing,1,Enterprise License 1yr,$4000.00,$4000.00
SO-1003,CloudNine Solutions,Sarah Lee,2026-02-20,$15000.00,Pending,3,Rack Server RS-4000,$3500.00,$10500.00
SO-1003,CloudNine Solutions,Sarah Lee,2026-02-20,$15000.00,Pending,6,SSD Storage 2TB,$750.00,$4500.00
```

### Sample watermark instructions: `watermark_instructions.csv`

```csv
page,text,description
*,Abhi GMG,"font:Helvetica, scale:1.2, opacity:0.35, rotation:45, color:0.3 0.3 0.7"
4,CONFIDENTIAL,"font:Helvetica, scale:0.3, opacity:0.3, rotation:0, pos:bc"
```

Pre-generated output files are included in `testdata/` for reference.

## Testing

```bash
# Run all tests
go test -v ./...

# Run with coverage
go test -cover ./...

# Run specific test groups
go test -v -run TestParseCSV ./...       # CSV parsing tests
go test -v -run TestResolvePages ./...   # Page spec tests
go test -v -run TestApply ./...          # Integration tests
```

### Test coverage breakdown

| Function | Coverage |
|----------|----------|
| `ParseCSV` | 92.6% |
| `ResolvePages` | 93.9% |
| `PageCount` | 100% |
| `Apply` | 89.2% |
| `DefaultOptions` | 100% |
| `WithOnTop` | 100% |
| `WithDefaultDesc` | 100% |
| **Total** | **96.2%** |

## Project Structure

```
pdfwatermark/
├── pdfwatermark.go           # Library implementation
├── pdfwatermark_test.go      # Unit + integration tests (42 tests)
├── example_sales_test.go     # Sales order demo tests
├── go.mod
├── go.sum
├── cmd/
│   └── demo/
│       └── main.go           # Demo: CSV data → PDF → watermark pipeline
└── testdata/
    ├── sales_orders_data.csv           # Sample input data
    ├── watermark_instructions.csv      # Sample watermark CSV
    ├── sales_orders_template.pdf       # Generated PDF (before watermark)
    └── sales_orders_watermarked.pdf    # Final output (with watermarks)
```

## Requirements

- Go 1.20+
- [pdfcpu](https://github.com/pdfcpu/pdfcpu) v0.9.1

## License

MIT
