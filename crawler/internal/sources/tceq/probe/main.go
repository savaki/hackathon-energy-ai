// Command probe is a throwaway live-verification tool for the TCEQ endpoints.
// It is excluded from the build and is run by hand with `go run`.
//
//go:build ignore

package main

import (
	"context"
	"encoding/json"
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
	p := filepath.Join(outDir, name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		fmt.Println("write:", err)
		return
	}
	fmt.Printf("  saved %s (%d bytes)\n", p, len(b))
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	c := fetch.New(fetch.Config{
		UserAgent:   "EnergyDataCrawler/0.1 (+https://github.com/matt/energy-crawler; contact: energy-crawler@example.invalid)",
		DefaultRate: fetch.HostRate{RequestsPerSecond: 0.34, Burst: 1},
	})

	// --- 1. robots posture ------------------------------------------------
	for _, u := range []string{
		"https://www2.tceq.texas.gov/airperm/index.cfm",
		"https://permit-search.tceq.texas.gov/psp-webservices/v1/token",
	} {
		if err := c.CheckRobots(ctx, u); err != nil {
			fmt.Printf("ROBOTS %s -> %v\n", u, err)
		} else {
			fmt.Printf("ROBOTS %s -> allowed\n", u)
		}
	}

	// --- 2. NSR: correct form (empty numerics OMITTED) --------------------
	good := map[string]string{
		"fuseaction":      "airpermits.validate_search_criteria",
		"RequestTimeout":  "3000",
		"unit_id":         "8340",
		"proj_status_txt": "PENDING",
		"date_option":     "rcv_dt",
		"date_range_from": "01/01/2026",
		"date_range_to":   "08/06/2026",
		"sort_dir":        "desc",
		"order_by":        "rcv_dt",
		"program":         "NSR",
		"out_form":        "text",
		"loc_cnty_name":   "",
		"addn_num_txt":    "",
		"addn_id_typ_txt": "",
		"cn_issue_to_txt": "",
		"proj_typ_txt":    "",
	}
	fmt.Println("\n== NSR good (unit_id=8340, empty numerics omitted) ==")
	resp, err := c.Do(ctx, core.Request{
		Method: "POST", URL: "https://www2.tceq.texas.gov/airperm/index.cfm",
		FormValues: good,
	})
	if resp != nil {
		fmt.Printf("  status=%d ct=%q len=%d final=%s\n", resp.StatusCode, resp.Headers["Content-Type"], len(resp.Body), resp.FinalURL)
		save("nsr_good.txt", resp.Body)
	}
	if err != nil {
		fmt.Println("  err:", err)
	}

	// --- 3. NSR: the quirk — empty numerics INCLUDED ----------------------
	fmt.Println("\n== NSR bad (empty numerics included) ==")
	bad := map[string]string{}
	for k, v := range good {
		bad[k] = v
	}
	for _, k := range []string{"proj_id", "tnrcc_region_cd", "account", "cn_ref_num_txt", "rn_ref_num_txt"} {
		bad[k] = ""
	}
	resp, err = c.Do(ctx, core.Request{
		Method: "POST", URL: "https://www2.tceq.texas.gov/airperm/index.cfm",
		FormValues: bad,
	})
	if resp != nil {
		fmt.Printf("  status=%d len=%d\n", resp.StatusCode, len(resp.Body))
		save("nsr_bad_numeric.html", resp.Body)
	}
	if err != nil {
		fmt.Println("  err:", err)
	}

	// --- 4. NSR: no unit_id, to size the noise ----------------------------
	fmt.Println("\n== NSR no unit_id ==")
	nou := map[string]string{}
	for k, v := range good {
		nou[k] = v
	}
	delete(nou, "unit_id")
	resp, err = c.Do(ctx, core.Request{
		Method: "POST", URL: "https://www2.tceq.texas.gov/airperm/index.cfm",
		FormValues: nou,
	})
	if resp != nil {
		fmt.Printf("  status=%d len=%d\n", resp.StatusCode, len(resp.Body))
		save("nsr_no_unit.txt", resp.Body)
	}
	if err != nil {
		fmt.Println("  err:", err)
	}

	// --- 5. Permit Search token -------------------------------------------
	fmt.Println("\n== permit-search token ==")
	resp, err = c.Do(ctx, core.Request{
		Method: "GET",
		URL:    "https://permit-search.tceq.texas.gov/psp-webservices/v1/token?appName=psp-frontend",
	})
	token := ""
	if resp != nil {
		fmt.Printf("  status=%d ct=%q len=%d\n", resp.StatusCode, resp.Headers["Content-Type"], len(resp.Body))
		save("token.json", resp.Body)
		token = string(resp.Body)
		var m map[string]any
		if json.Unmarshal(resp.Body, &m) == nil {
			ks := make([]string, 0, len(m))
			for k := range m {
				ks = append(ks, k)
			}
			fmt.Printf("  json keys: %v\n", ks)
			for _, k := range []string{"token", "access_token", "accessToken", "jwt"} {
				if s, ok := m[k].(string); ok {
					token = s
				}
			}
		}
	}
	if err != nil {
		fmt.Println("  err:", err)
	}
	if len(token) > 40 {
		fmt.Printf("  token prefix: %.40s...\n", token)
	}

	// --- 6. Permit Search: missing AppName header (expect 400/403) --------
	body := []byte(`{"keyword":"","normalizedAddress":"","radius":null,"latitude":null,"longitude":null,` +
		`"permitStatus":["NEW APPLICATION"],` +
		`"mediaPrograms":[{"mediaCd":"AIR","programDesc":["Air New Source"]}],` +
		`"pageable":{"paged":true,"pageNumber":0,"pageSize":50}}`)

	fmt.Println("\n== permit-search WITHOUT AppName header ==")
	resp, err = c.Do(ctx, core.Request{
		Method: "POST",
		URL:    "https://permit-search.tceq.texas.gov/psp-webservices/v1/search/permitsWithPages",
		Headers: map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer " + token,
		},
		Body: body,
	})
	if resp != nil {
		fmt.Printf("  status=%d len=%d body=%.300s\n", resp.StatusCode, len(resp.Body), resp.Body)
	}
	if err != nil {
		fmt.Println("  err:", err)
	}

	// --- 7. Permit Search: correct ----------------------------------------
	fmt.Println("\n== permit-search correct ==")
	resp, err = c.Do(ctx, core.Request{
		Method: "POST",
		URL:    "https://permit-search.tceq.texas.gov/psp-webservices/v1/search/permitsWithPages",
		Headers: map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer " + token,
			"AppName":       "psp-frontend",
		},
		Body: body,
	})
	if resp != nil {
		fmt.Printf("  status=%d ct=%q len=%d\n", resp.StatusCode, resp.Headers["Content-Type"], len(resp.Body))
		save("permitsearch_page0.json", resp.Body)
	}
	if err != nil {
		fmt.Println("  err:", err)
	}

	// --- 8. Permit Search: bad token (expect 401/403) ---------------------
	fmt.Println("\n== permit-search bad token ==")
	resp, err = c.Do(ctx, core.Request{
		Method: "POST",
		URL:    "https://permit-search.tceq.texas.gov/psp-webservices/v1/search/permitsWithPages",
		Headers: map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer not-a-real-token",
			"AppName":       "psp-frontend",
		},
		Body: body,
	})
	if resp != nil {
		fmt.Printf("  status=%d len=%d body=%.300s\n", resp.StatusCode, len(resp.Body), resp.Body)
	}
	if err != nil {
		fmt.Println("  err:", err)
	}
}
