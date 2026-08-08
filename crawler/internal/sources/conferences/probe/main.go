// Command probe is a throwaway live-verification tool for the conference
// sources. It is excluded from the build and is run by hand with `go run`.
//
//go:build ignore

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
)

const outDir = "/private/tmp/claude-501/-Users-matt-projects-hackathon-energy-hackathon/6b5a9c51-252a-4708-87bd-757025a583d5/scratchpad/probe-conf"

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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	c := fetch.New(fetch.Config{
		UserAgent:   "EnergyDataCrawler/0.1 (+https://github.com/matt/energy-crawler; contact: energy-crawler@example.invalid)",
		DefaultRate: fetch.HostRate{RequestsPerSecond: 0.5, Burst: 1},
	})

	// --- 1. robots posture ------------------------------------------------
	fmt.Println("== robots ==")
	for _, u := range []string{
		"https://conferenceapiagenda.s.cmshelp.dk/AgendaList/GetAllAgendaDataAllGastech",
		"https://tcagenda2023.s.cmshelp.dk/agendaList/GetAllAgendaSpeakersApiDataAll",
		"https://www.powergen.com/sitemap.xml",
		"https://www.distributech.com/sitemap.xml",
		"https://www.dtech-events.com/data-ai",
		"https://schedule.dcwpower.com/",
	} {
		if err := c.CheckRobots(ctx, u); err != nil {
			fmt.Printf("ROBOTS %s -> %v\n", u, err)
		} else {
			fmt.Printf("ROBOTS %s -> allowed\n", u)
		}
	}

	get := func(label, url string, file string) []byte {
		fmt.Printf("\n== %s ==\n  %s\n", label, url)
		resp, err := c.Do(ctx, core.Request{Method: "GET", URL: url})
		if resp != nil {
			fmt.Printf("  status=%d ct=%q len=%d final=%s\n",
				resp.StatusCode, resp.Headers["Content-Type"], len(resp.Body), resp.FinalURL)
			if file != "" && len(resp.Body) > 0 {
				save(file, resp.Body)
			}
		}
		if err != nil {
			fmt.Println("  err:", err)
			return nil
		}
		return resp.Body
	}

	// --- 2. Gastech agenda API --------------------------------------------
	body := get("gastech-2026 agenda",
		"https://conferenceapiagenda.s.cmshelp.dk/AgendaList/GetAllAgendaDataAllGastech?eventName=gastech-2026",
		"gastech-2026.json")
	if body != nil {
		describeAgenda(body)
	}

	// --- 3. sibling event slugs -------------------------------------------
	for _, slug := range []string{"adipec-2025", "egypes-2026", "aixenergy-2026", "gastech-2025"} {
		b := get("sibling "+slug,
			"https://conferenceapiagenda.s.cmshelp.dk/AgendaList/GetAllAgendaDataAllGastech?eventName="+slug,
			"sibling-"+slug+".json")
		if b != nil {
			describeAgenda(b)
		}
	}

	// --- 4. the separate speakers endpoint --------------------------------
	for _, u := range []string{
		"https://tcagenda2023.s.cmshelp.dk/agendaList/GetAllAgendaSpeakersApiDataAll?eventName=gastech-2025",
		"https://tcagenda2023.s.cmshelp.dk/agendaList/GetAllAgendaSpeakersApiDataAll?eventName=gastech-2026",
	} {
		b := get("speakers endpoint", u, "speakers-"+u[len(u)-12:]+".json")
		if b != nil {
			describeSpeakers(b)
		}
	}

	// --- 5. Clarion sitemaps ----------------------------------------------
	get("powergen sitemap index", "https://www.powergen.com/sitemap.xml", "powergen-sitemap.xml")
	get("powergen speakers sitemap", "https://www.powergen.com/__media/sitemap_speakers.xml", "powergen-sitemap-speakers.xml")
	get("powergen sessions sitemap", "https://www.powergen.com/__media/sitemap_2026-conference-sessions.xml", "powergen-sitemap-sessions.xml")

	// --- 6. one speaker page ----------------------------------------------
	if u := os.Getenv("SPEAKER_URL"); u != "" {
		get("speaker page", u, "powergen-speaker.html")
	}
	if u := os.Getenv("SESSION_URL"); u != "" {
		get("session page", u, "powergen-session.html")
	}
}

// describeAgenda prints the shape of a Gastech agenda payload.
func describeAgenda(b []byte) {
	var arr []map[string]any
	if err := json.Unmarshal(b, &arr); err != nil {
		var obj map[string]any
		err2 := json.Unmarshal(b, &obj)
		if err2 == nil {
			fmt.Printf("  TOP-LEVEL OBJECT, keys: %v\n", keys(obj))
			return
		}
		fmt.Printf("  not JSON: %v / %v\n", err, err2)
		return
	}
	fmt.Printf("  TOP-LEVEL ARRAY, %d sessions\n", len(arr))
	if len(arr) == 0 {
		return
	}
	fmt.Printf("  session keys: %v\n", keys(arr[0]))

	// datetime separator survey
	tSep, spaceSep := 0, 0
	var startSample, endSample string
	nullCount := map[string]int{}
	total := 0
	var speakerKeys []string
	for _, s := range arr {
		if v, ok := s["startDateTime"].(string); ok && v != "" {
			if startSample == "" {
				startSample = v
			}
			if len(v) > 10 && v[10] == 'T' {
				tSep++
			} else if len(v) > 10 && v[10] == ' ' {
				spaceSep++
			}
		}
		if v, ok := s["endDateTime"].(string); ok && v != "" {
			if endSample == "" {
				endSample = v
			}
		}
		users, _ := s["user"].([]any)
		for _, u := range users {
			um, ok := u.(map[string]any)
			if !ok {
				continue
			}
			total++
			if speakerKeys == nil {
				speakerKeys = keys(um)
			}
			for _, f := range []string{"email", "phone", "mobile", "city", "street", "postCode", "fax", "state", "poBox", "country", "biography", "jobTitle", "company", "avatar", "companyLogo", "linkedinLink", "salutation", "userRoles"} {
				v, present := um[f]
				if !present || v == nil || v == "" {
					nullCount[f]++
				}
			}
		}
	}
	fmt.Printf("  startDateTime sample=%q  Tsep=%d spacesep=%d\n", startSample, tSep, spaceSep)
	fmt.Printf("  endDateTime   sample=%q\n", endSample)
	fmt.Printf("  speaker rows (nested user[]): %d ; keys: %v\n", total, speakerKeys)
	if total > 0 {
		var fs []string
		for f, n := range nullCount {
			fs = append(fs, fmt.Sprintf("%s=%d/%d (%.1f%% empty)", f, n, total, 100*float64(n)/float64(total)))
		}
		sort.Strings(fs)
		for _, f := range fs {
			fmt.Println("   ", f)
		}
	}
	// a couple of extra shape questions
	if v, ok := arr[0]["sessionCategories"]; ok {
		fmt.Printf("  sessionCategories sample: %#v\n", v)
	}
	if v, ok := arr[0]["session_categories"]; ok {
		fmt.Printf("  session_categories sample: %#v\n", trunc(fmt.Sprintf("%#v", v)))
	}
	for _, k := range []string{"eventName", "eventId", "updatedAt", "createdAt", "pS_ModifiedDate", "publishedSessionDate", "room", "type", "hosted", "tags"} {
		if v, ok := arr[0][k]; ok {
			fmt.Printf("  %s = %#v\n", k, trunc(fmt.Sprintf("%v", v)))
		}
	}
}

func describeSpeakers(b []byte) {
	var arr []map[string]any
	if err := json.Unmarshal(b, &arr); err != nil {
		var obj map[string]any
		if err2 := json.Unmarshal(b, &obj); err2 == nil {
			fmt.Printf("  TOP-LEVEL OBJECT keys: %v\n", keys(obj))
			return
		}
		fmt.Printf("  not a JSON array: %v\n", err)
		if len(b) > 300 {
			b = b[:300]
		}
		fmt.Printf("  body: %s\n", b)
		return
	}
	fmt.Printf("  TOP-LEVEL ARRAY, %d speakers\n", len(arr))
	if len(arr) == 0 {
		return
	}
	fmt.Printf("  keys: %v\n", keys(arr[0]))
	filled := map[string]int{}
	for _, s := range arr {
		for k, v := range s {
			if v != nil && v != "" {
				filled[k]++
			}
		}
	}
	var fs []string
	for k, n := range filled {
		fs = append(fs, fmt.Sprintf("%s=%d/%d", k, n, len(arr)))
	}
	sort.Strings(fs)
	fmt.Printf("  fill: %v\n", fs)
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func trunc(s string) string {
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}
