// demo reads sales order data from a CSV, generates a PDF report from it,
// then applies "Abhi GMG" watermarks using the pdfwatermark library.
package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/abhikarode/pdfwatermark"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

type order struct {
	ID       string
	Customer string
	Contact  string
	Date     string
	Amount   string
	Status   string
	Items    []lineItem
}

type lineItem struct {
	Qty       string
	Item      string
	UnitPrice string
	Total     string
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	// --- Step 1: Write the sales order data CSV ---
	dataCSV := `order_id,customer,contact,order_date,amount,status,qty,item,unit_price,line_total
SO-1001,TechStart Inc.,Jane Smith,2026-01-15,$12500.00,Shipped,5,Widget Pro X100,$1200.00,$6000.00
SO-1001,TechStart Inc.,Jane Smith,2026-01-15,$12500.00,Shipped,10,Connector Cable 2m,$150.00,$1500.00
SO-1001,TechStart Inc.,Jane Smith,2026-01-15,$12500.00,Shipped,2,Power Supply PS-500,$2500.00,$5000.00
SO-1002,DataFlow Systems,Mike Chen,2026-02-03,$19750.00,Processing,20,Sensor Module SM-200,$450.00,$9000.00
SO-1002,DataFlow Systems,Mike Chen,2026-02-03,$19750.00,Processing,5,Gateway Hub GH-Pro,$1350.00,$6750.00
SO-1002,DataFlow Systems,Mike Chen,2026-02-03,$19750.00,Processing,1,Enterprise License 1yr,$4000.00,$4000.00
SO-1003,CloudNine Solutions,Sarah Lee,2026-02-20,$15000.00,Pending,3,Rack Server RS-4000,$3500.00,$10500.00
SO-1003,CloudNine Solutions,Sarah Lee,2026-02-20,$15000.00,Pending,6,SSD Storage 2TB,$750.00,$4500.00
`
	if err := os.WriteFile("sales_orders_data.csv", []byte(dataCSV), 0600); err != nil {
		return fmt.Errorf("writing data CSV: %w", err)
	}
	fmt.Println("✓ Created: sales_orders_data.csv (source data)")

	// --- Step 2: Parse the CSV into orders ---
	orders, err := parseOrders(dataCSV)
	if err != nil {
		return fmt.Errorf("parsing orders: %w", err)
	}

	// --- Step 3: Generate a PDF report from the order data ---
	pdfBytes, err := generateReport(orders)
	if err != nil {
		return fmt.Errorf("generating report: %w", err)
	}
	if err := os.WriteFile("sales_orders_template.pdf", pdfBytes, 0600); err != nil {
		return fmt.Errorf("writing template: %w", err)
	}
	fmt.Printf("✓ Created: sales_orders_template.pdf (%d bytes)\n", len(pdfBytes))

	// --- Step 4: Build watermark CSV and apply ---
	totalPages := 1 + len(orders) // summary + 1 per order
	wmCSV := buildWatermarkCSV(totalPages)
	if err := os.WriteFile("watermark_instructions.csv", []byte(wmCSV), 0600); err != nil {
		return fmt.Errorf("writing watermark CSV: %w", err)
	}
	fmt.Println("✓ Created: watermark_instructions.csv")

	outFile, err := os.Create("sales_orders_watermarked.pdf")
	if err != nil {
		return fmt.Errorf("creating output: %w", err)
	}
	defer outFile.Close()

	if err := os.Chmod(outFile.Name(), 0600); err != nil {
		return fmt.Errorf("setting output permissions: %w", err)
	}

	err = pdfwatermark.Apply(
		context.Background(),
		bytes.NewReader(pdfBytes),
		strings.NewReader(wmCSV),
		outFile,
		pdfwatermark.WithOnTop(true),
		pdfwatermark.WithPIIDetection(true),
		pdfwatermark.WithSensitivity(pdfwatermark.SensitivityConfidential),
		pdfwatermark.WithAuditCallback(func(e pdfwatermark.AuditEvent) error {
			fmt.Printf("  [AUDIT] op=%s entries=%d pages=%d sensitivity=%s encrypted=%v pii_checked=%v\n",
				e.OperationType, e.EntryCount, e.PageCount, e.Sensitivity, e.EncryptedOutput, e.PIICheckPerformed)
			return nil
		}),
		pdfwatermark.WithMetadata(&pdfwatermark.Metadata{
			Author:    "ACME Corporation",
			Title:     "Sales Order Report",
			Subject:   "Watermarked sales orders",
			Copyright: "\u00a9 2026 ACME Corporation. All rights reserved.",
		}),
	)
	if err != nil {
		return fmt.Errorf("applying watermarks: %w", err)
	}

	info, _ := outFile.Stat()
	fmt.Printf("✓ Created: sales_orders_watermarked.pdf (%d bytes)\n", info.Size())
	fmt.Println("\nPipeline: sales_orders_data.csv → PDF report → watermarked with 'Abhi GMG'")
	return nil
}

func parseOrders(raw string) ([]order, error) {
	r := csv.NewReader(strings.NewReader(raw))
	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parsing CSV: %w", err)
	}

	orderMap := make(map[string]*order)
	var orderIDs []string

	for _, row := range records[1:] { // skip header
		id := row[0]
		o, exists := orderMap[id]
		if !exists {
			o = &order{
				ID: id, Customer: row[1], Contact: row[2],
				Date: row[3], Amount: row[4], Status: row[5],
			}
			orderMap[id] = o
			orderIDs = append(orderIDs, id)
		}
		o.Items = append(o.Items, lineItem{
			Qty: row[6], Item: row[7], UnitPrice: row[8], Total: row[9],
		})
	}

	result := make([]order, 0, len(orderIDs))
	for _, id := range orderIDs {
		result = append(result, *orderMap[id])
	}
	return result, nil
}

func buildWatermarkCSV(totalPages int) string {
	return fmt.Sprintf(`page,text,description
*,Abhi GMG,"font:Helvetica, scale:1.2, opacity:0.35, rotation:45, color:0.3 0.3 0.7"
%d,CONFIDENTIAL,"font:Helvetica, scale:0.3, opacity:0.3, rotation:0, pos:bc"
`, totalPages)
}

// generateReport builds a PDF from the parsed orders using pdfcpu JSON Create.
// Page 1 = summary, pages 2..N = one per order.
func generateReport(orders []order) ([]byte, error) {
	var sb strings.Builder

	sb.WriteString(`{"paper":"A4","origin":"ul","fonts":{`)
	sb.WriteString(`"h1":{"name":"Helvetica","size":22,"col":"#1a1a2e"},`)
	sb.WriteString(`"h2":{"name":"Helvetica","size":14,"col":"#16213e"},`)
	sb.WriteString(`"bd":{"name":"Helvetica","size":10,"col":"#333333"},`)
	sb.WriteString(`"sm":{"name":"Courier","size":9,"col":"#555555"},`)
	sb.WriteString(`"ft":{"name":"Helvetica","size":8,"col":"#999999"}`)
	sb.WriteString(`},"pages":{`)

	// --- Page 1: Summary ---
	sb.WriteString(`"1":{"content":{"text":[`)
	texts := []string{
		t("ACME CORPORATION", "h1", 40, 40),
		t("Sales Order Report", "h2", 40, 70),
		t("Generated: 2026-02-25", "ft", 40, 95),
		t(fmt.Sprintf("Prepared for: Global Merchandise Group (GMG)  |  %d orders", len(orders)), "bd", 40, 130),
		t("Account Manager: Abhi K.", "bd", 40, 148),
		t("________________________________________________________", "ft", 40, 175),
		t("ORDER SUMMARY", "h2", 40, 200),
	}

	// Table header
	texts = append(texts, t("  #   Order ID    Customer                  Amount       Status", "sm", 40, 230))

	// Table rows — use integer cents to avoid float64 accumulation errors.
	y := 250
	var totalCents int64
	for i, o := range orders {
		line := fmt.Sprintf("  %d   %-10s  %-24s  %-12s %s", i+1, o.ID, o.Customer, o.Amount, o.Status)
		texts = append(texts, t(line, "bd", 40, y))
		y += 18

		totalCents += parseCents(o.Amount)
	}

	totalStr := fmt.Sprintf("$%d.%02d", totalCents/100, totalCents%100)
	texts = append(texts, t("________________________________________________________", "ft", 40, y+5))
	texts = append(texts, t(fmt.Sprintf("Total Revenue: %s", totalStr), "h2", 40, y+30))
	texts = append(texts, t("________________________________________________________", "ft", 40, y+55))
	texts = append(texts, t("See following pages for individual order details.", "ft", 40, y+80))

	sb.WriteString(strings.Join(texts, ","))
	sb.WriteString(`]}}`)

	// --- Pages 2..N: One per order ---
	for i, o := range orders {
		pageNum := i + 2
		sb.WriteString(fmt.Sprintf(`,"%d":{"content":{"text":[`, pageNum))

		lines := []string{
			t(fmt.Sprintf("ORDER DETAILS  -  %s", o.ID), "h1", 40, 40),
			t("________________________________________________________", "ft", 40, 68),
			t(fmt.Sprintf("Customer:      %s", o.Customer), "bd", 40, 95),
			t(fmt.Sprintf("Contact:       %s", o.Contact), "bd", 40, 113),
			t(fmt.Sprintf("Order Date:    %s", o.Date), "bd", 40, 131),
			t(fmt.Sprintf("Status:        %s", o.Status), "bd", 40, 149),
			t(fmt.Sprintf("Order Total:   %s", o.Amount), "bd", 40, 167),
			t("________________________________________________________", "ft", 40, 192),
			t("LINE ITEMS", "h2", 40, 217),
			t("  Qty   Item                          Unit Price    Total", "sm", 40, 245),
		}

		ly := 265
		for _, item := range o.Items {
			line := fmt.Sprintf("  %-4s  %-30s  %-12s  %s", item.Qty, item.Item, item.UnitPrice, item.Total)
			lines = append(lines, t(line, "bd", 40, ly))
			ly += 18
		}

		lines = append(lines, t("________________________________________________________", "ft", 40, ly+8))
		lines = append(lines, t(fmt.Sprintf("                              TOTAL:   %s", o.Amount), "h2", 40, ly+35))

		sb.WriteString(strings.Join(lines, ","))
		sb.WriteString(`]}}`)
	}

	sb.WriteString(`}}`)

	var buf bytes.Buffer
	conf := model.NewDefaultConfiguration()
	api.DisableConfigDir()
	if err := api.Create(nil, strings.NewReader(sb.String()), &buf, conf); err != nil {
		return nil, fmt.Errorf("generating PDF: %w", err)
	}
	return buf.Bytes(), nil
}

// parseCents converts a currency string like "$12,500.00" to 1250000 (cents).
// Returns 0 for unparseable values.
func parseCents(s string) int64 {
	s = strings.TrimPrefix(s, "$")
	s = strings.ReplaceAll(s, ",", "")
	parts := strings.SplitN(s, ".", 2)
	dollars, _ := strconv.ParseInt(parts[0], 10, 64)
	var cents int64
	if len(parts) == 2 {
		c := parts[1]
		if len(c) > 2 {
			c = c[:2]
		}
		if len(c) == 1 {
			c += "0"
		}
		cents, _ = strconv.ParseInt(c, 10, 64)
	}
	return dollars*100 + cents
}

// t builds a JSON text box entry. Uses encoding/json.Marshal for the value
// field to prevent JSON injection (newlines, backslashes, unicode).
func t(value, font string, dx, dy int) string {
	// json.Marshal produces a JSON string including surrounding quotes.
	safeValue, _ := json.Marshal(value)
	// Strip the surrounding quotes — we embed it in our own template.
	inner := string(safeValue[1 : len(safeValue)-1])
	return fmt.Sprintf(`{"value":"%s","font":{"name":"$%s"},"anchor":"topLeft","dx":%d,"dy":%d}`, inner, font, dx, dy)
}
