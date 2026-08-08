package rrc

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// GoAnywhere download mechanics, discovered live on 2026-08-08 and encoded
// here because nothing on the page documents them:
//
//  1. GET https://mft.rrc.texas.gov/link/<uuid> renders a JSF (PrimeFaces)
//     "PublicGoDrive" file listing. The response sets a JSESSIONID cookie and
//     embeds a javax.faces.ViewState token; both are required for step 2.
//  2. POST /webclient/godrive/PublicGoDrive.xhtml with fileList_SUBMIT=1, the
//     ViewState, and the clicked row's commandlink parameter (its own name as
//     both key and value, e.g. fileTable:0:j_id_2f=fileTable:0:j_id_2f),
//     sending the JSESSIONID cookie. The server answers 302 Found to
//     /link/godrivedownload; following it on the same session returns the file
//     bytes as application/force-download. Only JSESSIONID is needed — the
//     oam.Flash token cookie is not (verified by downloading with JSESSIONID
//     alone).
//
// The commandlink id (j_id_2f today) is a JSF auto-generated component id, so
// it is parsed out of each row's onclick attribute rather than hardcoded: a
// redeploy that renumbers the component tree must not break the crawler.
//
// The host sends Cache-Control: no-store and no validators, so conditional
// requests are useless here; change detection rides on the listing's
// "Modified" column and on content-hashing the downloaded bytes.

// goDriveDownloadPath is the JSF form action the listing posts back to.
const goDriveDownloadPath = "/webclient/godrive/PublicGoDrive.xhtml"

// GoDriveFile is one row of a GoAnywhere public-link file listing.
type GoDriveFile struct {
	// Name is the file name as listed.
	Name string
	// SubmitParam is the row's JSF commandlink parameter, posted back to
	// trigger the download.
	SubmitParam string
	// Modified is the listing's "Modified" timestamp. GoAnywhere renders it in
	// the server's local time with no zone; it is parsed as UTC because it is
	// used only as an opaque change marker, never as an instant.
	Modified time.Time
	// Size is the human-readable size column ("658.34 KB"), kept verbatim.
	Size string
}

// GoDriveListing is a parsed public-link page.
type GoDriveListing struct {
	// ViewState is the javax.faces.ViewState token for postbacks.
	ViewState string
	// Files are the listing rows in page order.
	Files []GoDriveFile
}

// Find returns the listed file with the given name.
func (l GoDriveListing) Find(name string) (GoDriveFile, bool) {
	for _, f := range l.Files {
		if f.Name == name {
			return f, true
		}
	}
	return GoDriveFile{}, false
}

var (
	viewStateRe = regexp.MustCompile(`name="javax\.faces\.ViewState"[^>]*value="([^"]*)"`)
	// fileRowRe matches one filename commandlink and its trailing Modified and
	// Size cells. The submit parameter is captured from addSubmitParam, the
	// name from the anchor text.
	fileRowRe = regexp.MustCompile(`addSubmitParam\('fileList',\{'(fileTable:\d+:[^']+)':'[^']*'\}\)[^>]*>([^<]+)</a></td><td[^>]*class="ModifiedOnColumn">([^<]*)</td><td[^>]*class="SizeColumn">([^<]*)</td>`)
)

// goDriveTimeLayout matches the listing's "8/8/26 9:45:46 AM" format.
const goDriveTimeLayout = "1/2/06 3:04:05 PM"

// ParseGoDriveListing extracts the ViewState and file rows from a GoAnywhere
// public-link page. A page with no recognisable file table is an error: it
// usually means the share was withdrawn or the UI changed shape, and either
// must fail loudly rather than report an empty share.
func ParseGoDriveListing(body []byte) (GoDriveListing, error) {
	var out GoDriveListing
	if m := viewStateRe.FindSubmatch(body); m != nil {
		out.ViewState = string(m[1])
	}
	if out.ViewState == "" {
		return out, fmt.Errorf("rrc: GoAnywhere listing has no javax.faces.ViewState (%d bytes)", len(body))
	}
	for _, m := range fileRowRe.FindAllSubmatch(body, -1) {
		f := GoDriveFile{
			SubmitParam: string(m[1]),
			Name:        strings.TrimSpace(html.UnescapeString(string(m[2]))),
			Size:        strings.TrimSpace(string(m[4])),
		}
		if ts := strings.TrimSpace(string(m[3])); ts != "" {
			if t, err := time.ParseInLocation(goDriveTimeLayout, ts, time.UTC); err == nil {
				f.Modified = t
			}
		}
		out.Files = append(out.Files, f)
	}
	if len(out.Files) == 0 {
		return out, fmt.Errorf("rrc: GoAnywhere listing has a ViewState but no file rows (%d bytes)", len(body))
	}
	return out, nil
}

// sessionCookie extracts the JSESSIONID pair from a listing response's
// Set-Cookie header. The fetch layer keeps no cookie jar by design, so the
// crawler carries the one cookie this flow needs explicitly.
func sessionCookie(resp *core.Response) (string, error) {
	for k, v := range resp.Headers {
		if !strings.EqualFold(k, "Set-Cookie") {
			continue
		}
		for part := range strings.SplitSeq(v, ";") {
			part = strings.TrimSpace(part)
			if strings.HasPrefix(part, "JSESSIONID=") {
				return part, nil
			}
		}
	}
	return "", fmt.Errorf("rrc: GoAnywhere listing response set no JSESSIONID cookie")
}

// goDrivePostURL resolves the postback URL against the link URL's origin.
func goDrivePostURL(linkURL string) (string, error) {
	u, err := url.Parse(linkURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("rrc: unusable GoAnywhere link URL %q", linkURL)
	}
	return u.Scheme + "://" + u.Host + goDriveDownloadPath, nil
}
