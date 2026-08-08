package rrc

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// This file decodes the OGA049M "Drilling Permit Master Plus Latitudes and
// Longitudes" export (daf420.dat) — a newline-delimited ASCII rendering of an
// IBM mainframe tape image. Each drilling-permit application is a group of
// records sharing a leading 2-character record key:
//
//	01 DAROOT    application root: status number, county, lease, operator,
//	             received date, status flag, permit number, issue date
//	02 DAPERMIT  permit master: well number, depth, dates, surface location
//	03 DAFIELD   one per proposed field: field number + proposed well type
//	04-13        field detail, restrictions, remarks, check register (unused)
//	14 DAW999A1  GIS surface lat/long (NAD27), one per permit
//	15 DAW999B1  GIS bottom-hole lat/long
//
// Positions below are 1-based byte columns verified against the live file on
// 2026-08-08. Two source quirks, both load-bearing:
//
//   - The manual's POS column matches the file exactly for record types 01 and
//     03, but is offset by +2 for type 02: every DAPERMIT position in the PDF
//     is two greater than the byte column in the file. The constants below are
//     the *file* positions, confirmed against real records (operator number,
//     received/issued dates, acreage, API number all line up).
//   - COBOL COMP (binary) fields are blanked in the ASCII export, but a few
//     stray non-ASCII bytes still occur; lines whose record key is not a known
//     type are counted and skipped rather than treated as fatal.
//
// Numeric fields with an implied decimal (PIC 9(6)V9(2)) are stored as digits
// only: "00006500" is 65.00.

// dafDate parses a CCYYMMDD field where all-zero (or blank) means "no date".
func dafDate(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" || s == "00000000" || len(s) != 8 {
		return time.Time{}
	}
	t, err := time.ParseInLocation("20060102", s, time.UTC)
	if err != nil {
		return time.Time{}
	}
	return t
}

// cut returns the 1-based inclusive byte range [from,to] of line, trimmed.
// Short lines yield what is present; a record trimmed of trailing spaces is
// normal in this export.
func cut(line string, from, to int) string {
	if from < 1 || from > len(line) {
		return ""
	}
	if to > len(line) {
		to = len(line)
	}
	return strings.TrimSpace(line[from-1 : to])
}

// impliedDecimal parses a PIC 9(n)V9(2) field: digits with two implied
// decimal places. Blank or non-numeric yields zero.
func impliedDecimal(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return float64(n) / 100
}

// dafInt parses a zoned numeric field. Blank or garbage yields zero.
func dafInt(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// ParseDailyFile decodes a daf420.dat export into one [DrillingPermit] per
// type-01 group, in file order. skipped counts lines whose record key was not
// a recognised type (stray binary from blanked COMP fields); it is reported so
// a sudden jump is visible in run notes.
func ParseDailyFile(body []byte) (permits []DrillingPermit, skipped int, err error) {
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)

	var cur *DrillingPermit
	flush := func() {
		if cur != nil {
			permits = append(permits, *cur)
			cur = nil
		}
	}
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if len(line) < 2 {
			skipped++
			continue
		}
		key := line[:2]
		if key != "01" && cur == nil {
			// Data before the first root record — or after a root we failed
			// to recognise. Count it; do not guess an owner for it.
			skipped++
			continue
		}
		switch key {
		case "01":
			flush()
			p := parseRoot(line)
			cur = &p
		case "02":
			parsePermitMaster(cur, line)
		case "03":
			f := PermitField{
				FieldNumber: cut(line, 3, 10),
				WellCode:    cut(line, 11, 11),
			}
			f.WellCodeText = wellCodeText(f.WellCode)
			cur.Fields = append(cur.Fields, f)
			if f.WellCode == "G" || f.WellCode == "B" {
				cur.GasWell = true
			}
		case "04", "05", "06", "07", "08", "09", "10", "11", "12", "13":
			// Field detail, restriction, remark and bookkeeping segments —
			// recognised and deliberately unparsed.
		case "14":
			cur.SurfaceLon, cur.SurfaceLat = parseCoords(line)
		case "15":
			cur.BottomLon, cur.BottomLat = parseCoords(line)
		default:
			skipped++
		}
	}
	if err := sc.Err(); err != nil {
		return nil, skipped, fmt.Errorf("rrc: reading daily permit file: %w", err)
	}
	flush()
	if len(permits) == 0 {
		return nil, skipped, fmt.Errorf("rrc: daily permit file contains no type-01 records (%d bytes, %d lines skipped)", len(body), skipped)
	}
	return permits, skipped, nil
}

// parseRoot decodes a type-01 DAROOT record. Positions match the OGA049M
// manual exactly for this type.
func parseRoot(line string) DrillingPermit {
	p := DrillingPermit{
		StatusNumber:   cut(line, 3, 9),
		CountyCode:     cut(line, 12, 14),
		LeaseName:      cut(line, 15, 46),
		District:       cut(line, 47, 48),
		OperatorNumber: cut(line, 49, 54),
		AppReceived:    dafDate(cut(line, 59, 66)),
		OperatorName:   cut(line, 67, 98),
		Status:         cut(line, 101, 101),
		WellNumber:     cut(line, 157, 162),
	}
	p.StatusText = statusText(p.Status)
	if n := cut(line, 113, 119); n != "" && n != "0000000" {
		p.PermitNumber = n
	}
	p.Issued = dafDate(cut(line, 120, 127))
	return p
}

// parsePermitMaster decodes a type-02 DAPERMIT record into the current
// permit. File positions are the manual's minus two — see the file comment.
func parsePermitMaster(p *DrillingPermit, line string) {
	if n := cut(line, 3, 9); n != "" && n != "0000000" {
		p.PermitNumber = n
	}
	if w := cut(line, 49, 54); w != "" {
		p.WellNumber = w
	}
	p.TotalDepthFt = dafInt(cut(line, 55, 59))
	p.TypeApplication = cut(line, 66, 67)
	p.TypeApplicationText = typeApplicationText(p.TypeApplication)
	if t := dafDate(cut(line, 122, 129)); !t.IsZero() {
		p.AppReceived = t
	}
	if t := dafDate(cut(line, 130, 137)); !t.IsZero() {
		p.Issued = t
	}
	p.Amended = dafDate(cut(line, 138, 145))
	p.Extended = dafDate(cut(line, 146, 153))
	p.Spud = dafDate(cut(line, 154, 161))
	p.Expired = dafDate(cut(line, 179, 186))
	p.SurfaceAcres = impliedDecimal(cut(line, 326, 333))
	p.MilesFromCity = impliedDecimal(cut(line, 334, 339))
	p.DirectionFromCity = cut(line, 340, 345)
	p.NearestCity = cut(line, 346, 358)
	p.Directional = cut(line, 482, 482) == "Y"
	p.Sidetrack = cut(line, 483, 483) == "Y"
	p.Horizontal = cut(line, 494, 494) == "Y"
	if api := cut(line, 503, 510); len(api) == 8 && api != "00000000" {
		p.APINumber = "42-" + api[:3] + "-" + api[3:]
	}
}

// parseCoords decodes a type-14/15 GIS coordinate record. Unlike every other
// segment these are not fixed-width: the live file renders them as
// "14: -95.4971106  31.6538054" (longitude then latitude, signed decimal).
func parseCoords(line string) (lon, lat float64) {
	rest := strings.TrimLeft(line[2:], ": \t")
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return 0, 0
	}
	lon, _ = strconv.ParseFloat(fields[0], 64)
	lat, _ = strconv.ParseFloat(fields[1], 64)
	return lon, lat
}
