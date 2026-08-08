package field_test

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

func TestIsNullDate_sentinelSpellings_allDetected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"canonical ERCOT sentinel", "1-1-1900", true},
		{"slash sentinel", "1/1/1900", true},
		{"zero padded dash", "01-01-1900", true},
		{"zero padded slash", "01/01/1900", true},
		{"iso sentinel", "1900-01-01", true},
		{"sentinel with midnight", "1-1-1900 0:00", true},
		{"sentinel with am time", "1/1/1900 12:00:00 AM", true},
		{"sentinel padded with nbsp", " 1-1-1900 ", true},
		{"excel serial one", "1", true},
		{"excel serial zero", "0", true},
		{"empty", "", true},
		{"n/a", "N/A", true},
		{"tbd", " TBD ", true},
		{"dash", "-", true},
		{"real date", "6/1/2027", false},
		{"real early date", "1901-02-03", false},
		{"garbage", "not a date", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := field.IsNullDate(tt.in); got != tt.want {
				t.Errorf("IsNullDate(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestDate_nullSentinel_returnsZeroTimeNotYear1900(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"1-1-1900", "1/1/1900", "1900-01-01", "", "N/A", "1-1-1900 0:00"} {
		got, err := field.Date(in)
		if err != nil {
			t.Fatalf("Date(%q) unexpected error: %v", in, err)
		}
		if !got.IsZero() {
			t.Errorf("Date(%q) = %v, want zero time", in, got)
		}
		if got.Year() == 1900 && !got.IsZero() {
			t.Errorf("Date(%q) leaked year 1900 into arithmetic", in)
		}
	}
}

func TestDate_realFormats_parsed(t *testing.T) {
	t.Parallel()
	utc := time.UTC
	tests := []struct {
		name string
		in   string
		want time.Time
	}{
		{"us slash", "6/1/2027", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"us slash padded", "06/01/2027", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"us dash", "6-1-2027", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"iso", "2027-06-01", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"iso slash", "2027/06/01", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"iso with time", "2027-06-01 13:45:00", time.Date(2027, 6, 1, 13, 45, 0, 0, utc)},
		{"rfc3339", "2027-06-01T13:45:00Z", time.Date(2027, 6, 1, 13, 45, 0, 0, utc)},
		{"us with am/pm", "6/1/2027 1:45:00 PM", time.Date(2027, 6, 1, 13, 45, 0, 0, utc)},
		{"month name comma", "Jun 1, 2027", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"long month name", "June 1, 2027", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"dd-mon-yyyy", "1-Jun-2027", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"two digit year", "6/1/27", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"compact", "20270601", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"excel serial", "46539", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
		{"excel serial with half day", "46539.5", time.Date(2027, 6, 1, 12, 0, 0, 0, utc)},
		{"newlines and nbsp around", "\n 6/1/2027 ", time.Date(2027, 6, 1, 0, 0, 0, 0, utc)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := field.Date(tt.in)
			if err != nil {
				t.Fatalf("Date(%q) error: %v", tt.in, err)
			}
			if !got.Equal(tt.want) {
				t.Errorf("Date(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestDate_rfc3339WithOffset_normalisedToUTC(t *testing.T) {
	t.Parallel()
	// An explicit non-Z offset must be converted to UTC, not returned in a
	// fixed-offset zone. Otherwise encoding/json serialises the same instant two
	// different ways and ContentHash reports a change that did not happen.
	// 21:45 at -05:00 is 02:45 the next day in UTC, so this also proves the
	// calendar day is taken after the offset is applied.
	got, err := field.Date("2027-06-01T21:45:00-05:00")
	if err != nil {
		t.Fatalf("Date: %v", err)
	}
	want := time.Date(2027, 6, 2, 2, 45, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Date = %v, want %v", got, want)
	}
	if got.Location() != time.UTC {
		t.Errorf("Location = %v, want UTC", got.Location())
	}
	if got.Day() != 2 {
		t.Errorf("Day = %d, want 2 — the offset was not applied before taking the calendar day", got.Day())
	}
	// The same instant written two ways must produce one value.
	other, err := field.Date("2027-06-02T02:45:00Z")
	if err != nil {
		t.Fatalf("Date: %v", err)
	}
	if !got.Equal(other) || got.Format(time.RFC3339) != other.Format(time.RFC3339) {
		t.Errorf("%v and %v should serialise identically", got, other)
	}
}

func TestDateIn_explicitOffsetWinsOverLocation(t *testing.T) {
	t.Parallel()
	central, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	// The value carries its own zone, so loc must be ignored rather than
	// re-stamping the wall clock and shifting the instant.
	got, err := field.DateIn("2027-06-01T21:45:00-05:00", central)
	if err != nil {
		t.Fatalf("DateIn: %v", err)
	}
	if want := time.Date(2027, 6, 2, 2, 45, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("DateIn = %v, want %v", got, want)
	}
}

func TestConvError_truncatesLongInput(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("z", 200)
	_, err := field.Float(long)
	if err == nil {
		t.Fatal("expected an error")
	}
	var ce *field.ConvError
	if !errors.As(err, &ce) {
		t.Fatalf("error %v is not *ConvError", err)
	}
	if n := len([]rune(ce.Input)); n != 65 {
		t.Errorf("Input has %d runes, want 64 plus the ellipsis", n)
	}
	if !strings.HasSuffix(ce.Input, "\u2026") {
		t.Errorf("Input %q should end with an ellipsis", ce.Input)
	}
}

func TestDate_garbage_returnsTypedError(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"not a date", "13/45/2027", "Q3 2027", "soon"} {
		_, err := field.Date(in)
		if err == nil {
			t.Fatalf("Date(%q) expected error, got nil", in)
		}
		if !errors.Is(err, field.ErrUnparseable) {
			t.Errorf("Date(%q) error %v does not wrap ErrUnparseable", in, err)
		}
		var ce *field.ConvError
		if !errors.As(err, &ce) {
			t.Fatalf("Date(%q) error %v is not *ConvError", in, err)
		}
		if ce.Kind != field.KindDate {
			t.Errorf("Date(%q) kind = %q, want %q", in, ce.Kind, field.KindDate)
		}
	}
}

func TestDate_excelSerialNotConfusedWithYear(t *testing.T) {
	t.Parallel()
	// A bare year must not be read as an Excel serial (2024 would be 1905).
	if _, err := field.Date("2024"); err == nil {
		t.Fatal(`Date("2024") should not parse as an Excel serial`)
	}
}

func TestDateIn_appliesLocation(t *testing.T) {
	t.Parallel()
	central, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	got, err := field.DateIn("6/1/2027 13:45", central)
	if err != nil {
		t.Fatalf("DateIn error: %v", err)
	}
	wantWall := time.Date(2027, 6, 1, 13, 45, 0, 0, central)
	if !got.Equal(wantWall) {
		t.Errorf("DateIn = %v, want %v", got, wantWall)
	}
}

func TestFloat_capacityValues_zeroAndNegativeArePreserved(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want float64
	}{
		{"plain", "123.4", 123.4},
		{"zero capacity is real data", "0", 0},
		{"negative capacity is real data (repowering)", "-15.5", -15.5},
		{"negative with unicode minus", "\u221215.5", -15.5},
		{"accounting negative", "(1,234.5)", -1234.5},
		{"thousands separator", "1,234.5", 1234.5},
		{"currency", "$1,200", 1200},
		{"percent kept as written", "45%", 45},
		{"unit suffix", "250 MW", 250},
		{"unit suffix with e", "5 MWe", 5},
		{"exponent", "1.5e3", 1500},
		{"padded", "   42.0   ", 42},
		{"empty is zero", "", 0},
		{"n/a is zero", "N/A", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := field.Float(tt.in)
			if err != nil {
				t.Fatalf("Float(%q) error: %v", tt.in, err)
			}
			if math.Abs(got-tt.want) > 1e-9 {
				t.Errorf("Float(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestFloat_garbage_returnsTypedError(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"pending", "1-2", "12.3.4"} {
		_, err := field.Float(in)
		if err == nil {
			t.Fatalf("Float(%q) expected error", in)
		}
		var ce *field.ConvError
		if !errors.As(err, &ce) || ce.Kind != field.KindFloat {
			t.Errorf("Float(%q) error = %v, want *ConvError of kind float", in, err)
		}
	}
}

func TestInt_conversions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		in      string
		want    int64
		wantErr bool
	}{
		{"plain", "42", 42, false},
		{"negative", "-7", -7, false},
		{"thousands", "1,200", 1200, false},
		{"float with zero fraction", "42.0", 42, false},
		{"accounting negative", "(42)", -42, false},
		{"empty", "", 0, false},
		{"refuses truncation", "42.5", 0, true},
		{"garbage", "many", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := field.Int(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Int(%q) expected error", tt.in)
				}
				return
			}
			if err != nil {
				t.Fatalf("Int(%q) error: %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("Int(%q) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

func TestBool_spellings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		want    bool
		wantErr bool
	}{
		{"Yes", true, false},
		{"y", true, false},
		{"TRUE", true, false},
		{"1", true, false},
		{"X", true, false},
		{"No", false, false},
		{"0", false, false},
		{"", false, false},
		{"N/A", false, false},
		{"maybe", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := field.Bool(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Bool(%q) expected error", tt.in)
				}
				return
			}
			if err != nil {
				t.Fatalf("Bool(%q) error: %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("Bool(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestNorm_collapsesRealWorldWhitespace(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"nbsp to space", "Capacity\u00a0(MW)", "Capacity (MW)"},
		{"embedded newline from merged cell", "Projected\nCOD", "Projected COD"},
		{"collapse runs", "Interconnecting   Entity", "Interconnecting Entity"},
		{"trim", "  INR  ", "INR"},
		{"strip bom", "\ufeffINR", "INR"},
		{"strip zero width", "IN\u200bR", "INR"},
		{"tabs", "Fuel\tType", "Fuel Type"},
		{"already clean", "GIM Study Phase", "GIM Study Phase"},
		{"empty", "   ", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := field.Norm(tt.in); got != tt.want {
				t.Errorf("Norm(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestKey_isNormalisedAndLowercased(t *testing.T) {
	t.Parallel()
	if field.Key("  CAPACITY (MW) ") != field.Key("Capacity (MW)") {
		t.Error("Key should match across case and whitespace variants")
	}
}

func TestEmpty_distinguishesEmptyFromNull(t *testing.T) {
	t.Parallel()
	if !field.Empty("    ") {
		t.Error("whitespace-only should be Empty")
	}
	if field.Empty("N/A") {
		t.Error("N/A is not Empty (it is IsNull)")
	}
	if !field.IsNull("N/A") {
		t.Error("N/A should be IsNull")
	}
}

func TestExcelSerialToTime_leapYearBug(t *testing.T) {
	t.Parallel()
	tests := []struct {
		serial float64
		want   time.Time
	}{
		{1, time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)},
		{59, time.Date(1900, 2, 28, 0, 0, 0, 0, time.UTC)},
		// 60 is Excel's phantom 1900-02-29. It has no real calendar date, so it
		// collides with 61 on 1900-03-01 — documented, and harmless because
		// Date() treats all of 1900 as null anyway.
		{60, time.Date(1900, 3, 1, 0, 0, 0, 0, time.UTC)},
		{61, time.Date(1900, 3, 1, 0, 0, 0, 0, time.UTC)},
		{46539, time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)},
		{46539.75, time.Date(2027, 6, 1, 18, 0, 0, 0, time.UTC)},
	}
	for _, tt := range tests {
		got := field.ExcelSerialToTime(tt.serial)
		if !got.Equal(tt.want) {
			t.Errorf("ExcelSerialToTime(%v) = %v, want %v", tt.serial, got, tt.want)
		}
	}
}

func FuzzDate_neverPanics(f *testing.F) {
	for _, s := range []string{"1-1-1900", "6/1/2027", "", "N/A", "46539", "2027-06-01T00:00:00Z", "\x00\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := field.Date(s)
		if err != nil && !got.IsZero() {
			t.Fatalf("Date(%q) returned both an error and a value", s)
		}
	})
}

func FuzzInt_neverPanics(f *testing.F) {
	for _, s := range []string{"42", "(42)", "1,200", "", "1e309", "9223372036854775808", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := field.Int(s)
		if err != nil && got != 0 {
			t.Fatalf("Int(%q) returned both an error and a value %d", s, got)
		}
	})
}

func FuzzFloat_neverPanics(f *testing.F) {
	for _, s := range []string{"-15.5", "(1,234.5)", "$0", "", "1e309", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_, _ = field.Float(s)
	})
}

func TestConvError_messageNamesTheValueAndKind(t *testing.T) {
	t.Parallel()
	_, err := field.Date("not a date")
	if err == nil {
		t.Fatal("expected an error")
	}
	msg := err.Error()
	for _, want := range []string{"not a date", "date"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q should contain %q", msg, want)
		}
	}
	ce := &field.ConvError{Kind: field.KindBool, Input: "maybe"}
	if got, want := ce.Error(), `field: cannot parse "maybe" as bool`; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(ce, field.ErrUnparseable) {
		t.Error("ConvError should wrap ErrUnparseable")
	}
}
