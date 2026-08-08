package ercot

import (
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// GenerationClass is the resolved technology of a project.
//
// It exists because ERCOT's Fuel column cannot be read on its own. 881 of the
// 1,797 rows in the July 2026 Large Gen sheet carry Fuel="OTH", and 877 of
// those are batteries — Technology="BA". Filtering or grouping on Fuel alone
// reports half the queue as "other" and finds no storage at all, which is the
// single most misleading thing this dataset does to a naive reader.
type GenerationClass string

const (
	// ClassBattery is battery energy storage: Technology="BA", whatever the
	// Fuel column says.
	ClassBattery GenerationClass = "battery"
	// ClassSolar is photovoltaic solar.
	ClassSolar GenerationClass = "solar"
	// ClassWind is wind.
	ClassWind GenerationClass = "wind"
	// ClassGasCombinedCycle is a combined-cycle gas plant.
	ClassGasCombinedCycle GenerationClass = "gas_combined_cycle"
	// ClassGasTurbine is a simple-cycle gas turbine.
	ClassGasTurbine GenerationClass = "gas_turbine"
	// ClassGasEngine is a reciprocating internal-combustion gas engine — the
	// technology behind most microgrid and data-centre on-site generation.
	ClassGasEngine GenerationClass = "gas_engine"
	// ClassSteamTurbine is a steam turbine.
	ClassSteamTurbine GenerationClass = "steam_turbine"
	// ClassNuclear is nuclear.
	ClassNuclear GenerationClass = "nuclear"
	// ClassHydro is hydroelectric.
	ClassHydro GenerationClass = "hydro"
	// ClassOil is oil-fired.
	ClassOil GenerationClass = "oil"
	// ClassOther is a genuinely unclassified project: Fuel="OTH" with a
	// Technology that is not storage.
	ClassOther GenerationClass = "other"
	// ClassUnknown means neither column carried a usable value.
	ClassUnknown GenerationClass = "unknown"
)

// IsStorage reports whether the class is battery storage.
func (g GenerationClass) IsStorage() bool { return g == ClassBattery }

// IsGas reports whether the class burns natural gas.
func (g GenerationClass) IsGas() bool {
	switch g {
	case ClassGasCombinedCycle, ClassGasTurbine, ClassGasEngine:
		return true
	}
	return false
}

// IsRenewable reports whether the class is wind or solar. Storage is
// deliberately excluded: a battery is not generation and its emissions profile
// is that of whatever charges it.
func (g GenerationClass) IsRenewable() bool { return g == ClassSolar || g == ClassWind }

// Classify resolves a project's technology from the Fuel and Technology
// columns.
//
// Technology is consulted first and Technology="BA" wins outright, because
// that is the rule that recovers the 877 batteries hiding under Fuel="OTH".
func Classify(fuel, technology string) GenerationClass {
	f := strings.ToUpper(field.Norm(fuel))
	t := strings.ToUpper(field.Norm(technology))

	// Technology="BA" is storage regardless of fuel. This is the whole point.
	if t == "BA" {
		return ClassBattery
	}

	switch f {
	case "SOL":
		return ClassSolar
	case "WIN":
		return ClassWind
	case "NUC":
		return ClassNuclear
	case "HYD", "WAT":
		return ClassHydro
	case "OIL":
		return ClassOil
	case "GAS":
		switch t {
		case "CC":
			return ClassGasCombinedCycle
		case "GT":
			return ClassGasTurbine
		case "IC":
			return ClassGasEngine
		case "ST":
			return ClassSteamTurbine
		}
		// Gas with an unrecognised prime mover is still gas; a turbine is the
		// safest assumption and the caller keeps the raw columns either way.
		return ClassGasTurbine
	}

	// Fall back to the technology column when the fuel is "OTH" or blank.
	switch t {
	case "PV":
		return ClassSolar
	case "WT":
		return ClassWind
	case "CC":
		return ClassGasCombinedCycle
	case "GT":
		return ClassGasTurbine
	case "IC":
		return ClassGasEngine
	case "ST":
		return ClassSteamTurbine
	}

	if f == "" && t == "" {
		return ClassUnknown
	}
	return ClassOther
}

// updateSheetFuels maps the spelled-out Fuel values used on the Inactive,
// Cancellation and Commissioning sheets to a class. Those sheets do not carry a
// Technology column and write "Battery Storage" rather than OTH/BA, so the
// coded classifier cannot be reused directly.
var updateSheetFuels = map[string]GenerationClass{
	"battery storage": ClassBattery,
	"battery":         ClassBattery,
	"storage":         ClassBattery,
	"solar":           ClassSolar,
	"wind":            ClassWind,
	"gas":             ClassGasTurbine,
	"natural gas":     ClassGasTurbine,
	"nuclear":         ClassNuclear,
	"hydro":           ClassHydro,
	"water":           ClassHydro,
	"oil":             ClassOil,
	"other":           ClassOther,
}

// ClassifyFuelText resolves the spelled-out Fuel values of the update sheets
// ("Battery Storage", "Solar", "Wind"), falling back to [Classify] for a coded
// value.
func ClassifyFuelText(fuel string) GenerationClass {
	f := field.Norm(fuel)
	if f == "" {
		return ClassUnknown
	}
	if c, ok := updateSheetFuels[strings.ToLower(f)]; ok {
		return c
	}
	return Classify(f, "")
}
