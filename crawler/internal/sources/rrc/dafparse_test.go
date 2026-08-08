package rrc_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/rrc"
)

// loadFixture reads a testdata file.
func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func date(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// TestParseDailyFile_fixture pins the parser against three real permit groups
// trimmed from the live daf420.dat of 2026-08-08: a vertical oil well, a
// horizontal oil well and a horizontal gas well.
func TestParseDailyFile_fixture(t *testing.T) {
	permits, skipped, err := rrc.ParseDailyFile(loadFixture(t, "daf420_sample.dat"))
	if err != nil {
		t.Fatalf("ParseDailyFile: %v", err)
	}
	if skipped != 0 {
		t.Errorf("skipped = %d, want 0", skipped)
	}
	if len(permits) != 3 {
		t.Fatalf("len(permits) = %d, want 3", len(permits))
	}

	// Permit 1: vertical oil well near Slocum, Anderson County.
	p := permits[0]
	want := rrc.DrillingPermit{
		StatusNumber:        "0916248",
		PermitNumber:        "0916248",
		APINumber:           "42-001-32872",
		CountyCode:          "001",
		District:            "06",
		LeaseName:           "THOMPSON",
		WellNumber:          "3",
		OperatorNumber:      "872178",
		OperatorName:        "TSAR ENERGY, LLC",
		Status:              "A",
		StatusText:          "approved",
		TypeApplication:     "01",
		TypeApplicationText: "drill new well",
		AppReceived:         date(2026, 6, 4),
		Issued:              date(2026, 8, 4),
		Expired:             date(2028, 8, 4),
		TotalDepthFt:        710,
		SurfaceAcres:        65,
		MilesFromCity:       2.5,
		DirectionFromCity:   "NW",
		NearestCity:         "SLOCUM",
		Fields: []rrc.PermitField{
			{FieldNumber: "84144001", WellCode: "O", WellCodeText: "oil"},
		},
		SurfaceLat: 31.6538054,
		SurfaceLon: -95.4971106,
		BottomLat:  31.6538054,
		BottomLon:  -95.4971106,
	}
	assertPermit(t, "THOMPSON", p, want)

	// Permit 2: horizontal well in Andrews County; the bottom hole lands away
	// from the surface location.
	p = permits[1]
	if p.StatusNumber != "0917198" || p.LeaseName != "MABEE DDA A55" {
		t.Fatalf("permit 2 = %s %q", p.StatusNumber, p.LeaseName)
	}
	if !p.Horizontal {
		t.Errorf("MABEE: Horizontal = false, want true")
	}
	if p.WellNumber != "1012MH" {
		t.Errorf("MABEE: WellNumber = %q, want 1012MH", p.WellNumber)
	}
	if p.TotalDepthFt != 12000 {
		t.Errorf("MABEE: TotalDepthFt = %d, want 12000", p.TotalDepthFt)
	}
	if p.APINumber != "42-003-49403" {
		t.Errorf("MABEE: APINumber = %q", p.APINumber)
	}
	if p.SurfaceAcres != 1328.26 {
		t.Errorf("MABEE: SurfaceAcres = %v, want 1328.26", p.SurfaceAcres)
	}
	if p.BottomLat == p.SurfaceLat {
		t.Errorf("MABEE: bottom hole equals surface for a horizontal well")
	}

	// Permit 3: the gas-to-power signal — a horizontal gas well near Lufkin.
	p = permits[2]
	if p.StatusNumber != "0917564" || p.LeaseName != "STONEROLLER" {
		t.Fatalf("permit 3 = %s %q", p.StatusNumber, p.LeaseName)
	}
	if !p.GasWell {
		t.Errorf("STONEROLLER: GasWell = false, want true")
	}
	if len(p.Fields) != 1 || p.Fields[0].WellCode != "G" || p.Fields[0].WellCodeText != "gas" {
		t.Errorf("STONEROLLER: Fields = %+v", p.Fields)
	}
	if p.OperatorName != "CATURUS ENERGY, LLC" {
		t.Errorf("STONEROLLER: OperatorName = %q", p.OperatorName)
	}
	if p.AppReceived != date(2026, 7, 31) || p.Issued != date(2026, 8, 7) {
		t.Errorf("STONEROLLER: dates received %v issued %v", p.AppReceived, p.Issued)
	}
	if p.NearestCity != "LUFKIN" {
		t.Errorf("STONEROLLER: NearestCity = %q", p.NearestCity)
	}
	if p.SurfaceLon != -94.6707130 || p.SurfaceLat != 31.4271470 {
		t.Errorf("STONEROLLER: surface = %v, %v", p.SurfaceLon, p.SurfaceLat)
	}
}

func assertPermit(t *testing.T, name string, got, want rrc.DrillingPermit) {
	t.Helper()
	if got.StatusNumber != want.StatusNumber ||
		got.PermitNumber != want.PermitNumber ||
		got.APINumber != want.APINumber ||
		got.CountyCode != want.CountyCode ||
		got.District != want.District ||
		got.LeaseName != want.LeaseName ||
		got.WellNumber != want.WellNumber ||
		got.OperatorNumber != want.OperatorNumber ||
		got.OperatorName != want.OperatorName ||
		got.Status != want.Status ||
		got.StatusText != want.StatusText ||
		got.TypeApplication != want.TypeApplication ||
		got.TypeApplicationText != want.TypeApplicationText ||
		!got.AppReceived.Equal(want.AppReceived) ||
		!got.Issued.Equal(want.Issued) ||
		!got.Expired.Equal(want.Expired) ||
		got.TotalDepthFt != want.TotalDepthFt ||
		got.SurfaceAcres != want.SurfaceAcres ||
		got.MilesFromCity != want.MilesFromCity ||
		got.DirectionFromCity != want.DirectionFromCity ||
		got.NearestCity != want.NearestCity ||
		got.SurfaceLat != want.SurfaceLat ||
		got.SurfaceLon != want.SurfaceLon ||
		got.BottomLat != want.BottomLat ||
		got.BottomLon != want.BottomLon {
		t.Errorf("%s:\n got  %+v\n want %+v", name, got, want)
	}
	if len(got.Fields) != len(want.Fields) {
		t.Errorf("%s: fields %+v, want %+v", name, got.Fields, want.Fields)
		return
	}
	for i := range got.Fields {
		if got.Fields[i] != want.Fields[i] {
			t.Errorf("%s: field %d = %+v, want %+v", name, i, got.Fields[i], want.Fields[i])
		}
	}
}

// TestParseDailyFile_rejectsGarbage pins the loud-failure contract: bytes that
// are not an OGA049M export must error, not produce zero records silently.
func TestParseDailyFile_rejectsGarbage(t *testing.T) {
	for _, body := range []string{"", "<html>error</html>", "totally not a tape image\n99garbage\n"} {
		if _, _, err := rrc.ParseDailyFile([]byte(body)); err == nil {
			t.Errorf("ParseDailyFile(%q): no error", body)
		}
	}
}

// TestParseDailyFile_skipsStrayLines verifies that unrecognised record keys
// (stray binary from blanked COMP fields) are counted, not fatal, and do not
// interrupt the surrounding permit group.
func TestParseDailyFile_skipsStrayLines(t *testing.T) {
	fixture := loadFixture(t, "daf420_sample.dat")
	withGarbage := append([]byte("\xff\xfe stray binary line\n"), fixture...)
	permits, skipped, err := rrc.ParseDailyFile(withGarbage)
	if err != nil {
		t.Fatalf("ParseDailyFile: %v", err)
	}
	if skipped != 1 {
		t.Errorf("skipped = %d, want 1", skipped)
	}
	if len(permits) != 3 {
		t.Errorf("len(permits) = %d, want 3", len(permits))
	}
}
