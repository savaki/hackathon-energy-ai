package fetchpipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	defaultPUCTBaseURL = "https://interchange.puc.texas.gov"
	dailyFilingsPath   = "/search/dailyfilings/"
	maxPUCTPageBytes   = 16 << 20
)

var dailyColumns = []string{
	"Control Number", "Item Number", "Item Type", "Date Filed",
	"Utility Type", "Filing Party", "Filing Description",
}

type FetchResult struct {
	Body      []byte
	SourceURL string
	FetchedAt time.Time
	From      time.Time
	To        time.Time
}

type PUCTClient struct {
	http    *http.Client
	baseURL string
	now     func() time.Time
	contact string
}

func NewPUCTClient(contactEmail string) (*PUCTClient, error) {
	if strings.TrimSpace(contactEmail) == "" {
		return nil, errors.New("CONTACT_EMAIL is required")
	}
	return &PUCTClient{
		http:    &http.Client{Timeout: 45 * time.Second},
		baseURL: defaultPUCTBaseURL,
		now:     time.Now,
		contact: strings.TrimSpace(contactEmail),
	}, nil
}

func (c *PUCTClient) Fetch(ctx context.Context, from, to time.Time) (FetchResult, error) {
	if from.IsZero() || to.IsZero() || from.After(to) {
		return FetchResult{}, errors.New("invalid PUCT date range")
	}
	query := url.Values{
		"DateFiledFrom": {from.Format("01/02/2006")},
		"DateFiledTo":   {to.Format("01/02/2006")},
		"UtilityType":   {"E"},
	}
	rawURL := strings.TrimSuffix(c.baseURL, "/") + dailyFilingsPath + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return FetchResult{}, fmt.Errorf("create PUCT request: %w", err)
	}
	req.Header.Set("User-Agent", "EnergyDataCrawler/1.0 (+mailto:"+c.contact+")")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := c.http.Do(req)
	if err != nil {
		return FetchResult{}, fmt.Errorf("fetch PUCT daily filings: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPUCTPageBytes+1))
	if err != nil {
		return FetchResult{}, fmt.Errorf("read PUCT daily filings: %w", err)
	}
	if len(body) > maxPUCTPageBytes {
		return FetchResult{}, fmt.Errorf("PUCT daily page exceeds %d bytes", maxPUCTPageBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return FetchResult{}, fmt.Errorf("PUCT daily filings returned %d: %.500s", resp.StatusCode, body)
	}
	finalURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return FetchResult{
		Body: body, SourceURL: finalURL, FetchedAt: c.now().UTC(),
		From: from.UTC(), To: to.UTC(),
	}, nil
}

func ParseDailyFilings(body []byte, sourceURL string) ([]DailyFiling, error) {
	root, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("parse PUCT HTML: %w", err)
	}
	for _, table := range findElements(root, "table") {
		rows := tableRows(table)
		header := -1
		for i, row := range rows {
			cells := rowCells(row)
			if cellsMatch(cells, dailyColumns) {
				header = i
				break
			}
		}
		if header < 0 {
			continue
		}

		var filings []DailyFiling
		for _, row := range rows[header+1:] {
			cells := rowCells(row)
			if len(cells) < len(dailyColumns) || isSpannedRow(row) {
				continue
			}
			f := DailyFiling{
				ControlNumber:     cells[0],
				ItemNumber:        cells[1],
				ItemType:          cells[2],
				DateFiled:         cells[3],
				UtilityType:       cells[4],
				FilingParty:       cells[5],
				FilingDescription: cells[6],
			}
			if f.ControlNumber == "" || f.ItemNumber == "" {
				continue
			}
			f.DocumentsURL = documentsURL(sourceURL, f.ControlNumber, f.ItemNumber)
			filings = append(filings, f)
		}
		return filings, nil
	}
	return nil, errors.New("PUCT daily filings results table not found")
}

func documentsURL(sourceURL, controlNumber, itemNumber string) string {
	base := strings.TrimSuffix(defaultPUCTBaseURL, "/")
	if parsed, err := url.Parse(sourceURL); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		base = parsed.Scheme + "://" + parsed.Host
	}
	return base + "/search/documents/?" + url.Values{
		"controlNumber": {controlNumber},
		"itemNumber":    {itemNumber},
	}.Encode()
}

func findElements(root *html.Node, name string) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == name {
			out = append(out, n)
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	return out
}

func tableRows(table *html.Node) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n != table && n.Type == html.ElementNode && n.Data == "table" {
			return
		}
		if n.Type == html.ElementNode && n.Data == "tr" {
			out = append(out, n)
			return
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(table)
	return out
}

func rowCells(row *html.Node) []string {
	var cells []string
	for child := row.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && (child.Data == "td" || child.Data == "th") {
			cells = append(cells, nodeText(child))
		}
	}
	return cells
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			b.WriteString(node.Data)
			b.WriteByte(' ')
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(strings.ReplaceAll(b.String(), "\u00a0", " ")), " ")
}

func cellsMatch(got, want []string) bool {
	if len(got) < len(want) {
		return false
	}
	for i := range want {
		if !strings.EqualFold(strings.TrimSpace(got[i]), want[i]) {
			return false
		}
	}
	return true
}

func isSpannedRow(row *html.Node) bool {
	for child := row.FirstChild; child != nil; child = child.NextSibling {
		if child.Type != html.ElementNode || (child.Data != "td" && child.Data != "th") {
			continue
		}
		for _, attr := range child.Attr {
			if attr.Key == "colspan" && attr.Val != "" && attr.Val != "1" {
				return true
			}
		}
	}
	return false
}
