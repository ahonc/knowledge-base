package mcpserver

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// presence mirrors the Crystal tools' str helper: strip outer whitespace and
// treat whitespace-only text as absent.
func presence(value string) string {
	return strings.TrimSpace(value)
}

// crystalInt32 reproduces Crystal's narrowing Int64#to_i before repository
// calls. Without it Go's 64-bit int accepts values Crystal rejects, and a huge
// LIMIT can turn a silly input into a hundred-kilobyte tool response.
func crystalInt32(value int) (int, bool) {
	if value < math.MinInt32 || value > math.MaxInt32 {
		return 0, false
	}
	return value, true
}

func overflowErrorText() string {
	return "Error (OverflowError): Arithmetic overflow"
}

// parseOptionalDate mirrors Crystal's parse_date helper: malformed optional
// dates are treated as absent rather than as validation failures.
func parseOptionalDate(raw string) *time.Time {
	if raw == "" {
		return nil
	}
	parsed, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return nil
	}
	return &parsed
}

// missingStrings formats the Crystal MCP layer's required-argument error.
// Arguments alternate field name and value; whitespace-only values are missing
// because Crystal normalized them with strip.presence before validating.
func missingStrings(nameValues ...string) string {
	if len(nameValues)%2 != 0 {
		panic("missingStrings requires name/value pairs")
	}
	missing := make([]string, 0, len(nameValues)/2)
	for i := 0; i < len(nameValues); i += 2 {
		if strings.TrimSpace(nameValues[i+1]) == "" {
			missing = append(missing, nameValues[i])
		}
	}
	if len(missing) == 0 {
		return ""
	}
	plural := "s"
	if len(missing) == 1 {
		plural = ""
	}
	return fmt.Sprintf("Error: missing required argument%s: %s.", plural, strings.Join(missing, ", "))
}

// truncateRunes clips user-facing previews without splitting a UTF-8 rune.
// Crystal strings index by character, so compatibility previews are measured
// in runes rather than bytes.
func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}
