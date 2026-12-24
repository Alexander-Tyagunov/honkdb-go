package lobsterdb

import (
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const maxName = 255

// Decimal is an exact number with at most nine digits after the point. The zero value is 0. Two equal
// numbers are equal with ==.
type Decimal struct {
	// The shortest text, and empty for 0.
	text string
}

// ParseDecimal reads a text such as "-12.5".
func ParseDecimal(text string) (Decimal, error) {
	digits, isNegative := strings.CutPrefix(text, "-")
	whole, part, hasPoint := strings.Cut(digits, ".")
	if !isDigits(whole) || hasPoint && !isDigits(part) || len(whole) > 29 || len(part) > 9 {
		return Decimal{}, refuse("a decimal has at most 29 digits before the point and 9 after it")
	}
	whole, part = strings.TrimLeft(whole, "0"), strings.TrimRight(part, "0")
	if whole == "" && part == "" {
		return Decimal{}, nil
	}
	if whole == "" {
		whole = "0"
	}
	if part != "" {
		whole += "." + part
	}
	if isNegative {
		whole = "-" + whole
	}
	return Decimal{whole}, nil
}

// String returns the shortest exact text.
func (d Decimal) String() string {
	if d.text == "" {
		return "0"
	}
	return d.text
}

// Rat returns the exact number for a calculation.
func (d Decimal) Rat() *big.Rat {
	// The text has only digits, a sign and a point, so this cannot fail.
	number, _ := new(big.Rat).SetString(d.String())
	return number
}

// Date is a day in the calendar.
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// ParseDate reads a text such as "2026-01-31".
func ParseDate(text string) (Date, error) {
	t, err := time.Parse(time.DateOnly, text)
	if err != nil || t.Year() < 1 {
		return Date{}, refuse("a date has the form 2026-01-31")
	}
	return Date{t.Year(), t.Month(), t.Day()}, nil
}

// String returns the date as 2006-01-02.
func (d Date) String() string { return fmt.Sprintf("%04d-%02d-%02d", d.Year, int(d.Month), d.Day) }

// Appointment is a local time with its own time zone.
type Appointment struct {
	// Local is what a clock on the wall shows, such as "2027-05-03T09:00".
	Local string
	// Zone is a name such as "Europe/Paris".
	Zone string
}

// String returns the appointment as 2027-05-03T09:00:00[Europe/Paris]. Local can be without the seconds.
func (a Appointment) String() string {
	local := a.Local
	if _, err := time.Parse("2006-01-02T15:04", local); err == nil {
		local += ":00"
	}
	return local + "[" + a.Zone + "]"
}

func parseAppointment(text string) (Appointment, bool) {
	local, zone, ok := strings.Cut(text, "[")
	zone, hasEnd := strings.CutSuffix(zone, "]")
	return Appointment{local, zone}, ok && hasEnd && local != "" && zone != ""
}

func isDigits(text string) bool {
	return text != "" && strings.IndexFunc(text, func(c rune) bool { return c < '0' || c > '9' }) < 0
}

// isPlain accepts a name of 1 to 255 bytes without control characters.
func isPlain(text string) bool {
	return text != "" && len(text) <= maxName && utf8.ValidString(text) &&
		strings.IndexFunc(text, unicode.IsControl) < 0
}
