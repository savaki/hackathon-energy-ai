// Command probe is a throwaway live-verification tool for the PUCT Interchange.
//
//go:build ignore

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
)

const outDir = "/private/tmp/claude-501/-Users-matt-projects-hackathon-energy-hackathon/6b5a9c51-252a-4708-87bd-757025a583d5/scratchpad/probe"

func save(name string, b []byte) {
	_ = os.MkdirAll(outDir, 0o755)
	_ = os.WriteFile(filepath.Join(outDir, name), b, 0o644)
	fmt.Printf("  saved %s (%d bytes)\n", name, len(b))
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	c := fetch.New(fetch.Config{
		DefaultRate:    fetch.HostRate{RequestsPerSecond: 0.34, Burst: 1},
		RedirectPolicy: fetch.RedirectNone, // we want to SEE the 302 trap
	})

	if err := c.CheckRobots(ctx, "https://interchange.puc.texas.gov/search/filings/"); err != nil {
		fmt.Println("ROBOTS ->", err)
	} else {
		fmt.Println("ROBOTS -> allowed")
	}

	get := func(label, u, file string) {
		fmt.Printf("\n== %s ==\n  %s\n", label, u)
		r, err := c.Do(ctx, core.Request{Method: "GET", URL: u})
		if r != nil {
			fmt.Printf("  status=%d ct=%q len=%d loc=%q\n",
				r.StatusCode, r.Headers["Content-Type"], len(r.Body), r.Headers["Location"])
			if file != "" {
				save(file, r.Body)
			}
		}
		if err != nil {
			fmt.Println("  err:", err)
		}
	}

	// 1. the search UI page — read the form field names off it
	get("search UI page", "https://interchange.puc.texas.gov/search/filings/", "puct_ui_filings.html")

	// 2. daily filings, spec's parameter set
	get("dailyfilings spec params",
		"https://interchange.puc.texas.gov/search/dailyfilings/?DateFiledFrom=08%2F04%2F2026&DateFiledTo=08%2F05%2F2026&UtilityType=E",
		"puct_daily_spec.html")

	// 3. the WRONG path, to confirm the trap
	get("WRONG path /search/daily/",
		"https://interchange.puc.texas.gov/search/daily/?DateFiledFrom=08%2F04%2F2026&DateFiledTo=08%2F05%2F2026&UtilityType=E",
		"")

	// 4. docket search via /search/search/ with a guessed-complete param set
	get("docket 35077 via /search/search/",
		"https://interchange.puc.texas.gov/search/search/?ControlNumber=35077&ItemMatch=Equal&DocumentType=&DateFiledFrom=&DateFiledTo=&Sort=DateFiled&Order=Desc",
		"puct_35077_guess.html")

	// 5. the WRONG results path
	get("WRONG path /search/filings/ as results",
		"https://interchange.puc.texas.gov/search/filings/?ControlNumber=35077",
		"")
}
