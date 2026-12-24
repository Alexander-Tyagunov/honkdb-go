package lobsterdb

import (
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// RecordView has the fields that [Client.Edit] read. Each method takes the name of a field. It returns an error for
// a name that is not in the list of the edit, for a field of another type, and for null. So a missing value never
// counts as 0. IsNull tells about null.
type RecordView struct {
	fields map[string]viewValue
}

type viewValue struct {
	kind  string
	value any
}

func (r RecordView) summary() string { return fmt.Sprintf("RecordView(%d fields)", len(r.fields)) }

// Format hides the values.
func (r RecordView) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the values in log/slog.
func (r RecordView) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// IsNull tells if the field has no value.
func (r RecordView) IsNull(field string) (bool, error) {
	found, ok := r.fields[field]
	if !ok {
		return false, refuse("the field is not in the list of this edit")
	}
	return found.value == nil, nil
}

// Int returns an int.
func (r RecordView) Int(field string) (int64, error) { return view[int64](r, field, "int") }

// Link returns the id of the record that a link names.
func (r RecordView) Link(field string) (int64, error) { return view[int64](r, field, "link") }

// Float returns a float.
func (r RecordView) Float(field string) (float64, error) { return view[float64](r, field, "float") }

// Decimal returns a decimal, or an amount of money without its currency.
func (r RecordView) Decimal(field string) (Decimal, error) {
	return view[Decimal](r, field, "decimal", "money")
}

// Bool returns a bool.
func (r RecordView) Bool(field string) (bool, error) { return view[bool](r, field, "bool") }

// Text returns a string or a choice.
func (r RecordView) Text(field string) (string, error) {
	return view[string](r, field, "string", "choice")
}

// Date returns a date.
func (r RecordView) Date(field string) (Date, error) { return view[Date](r, field, "date") }

// Time returns a timestamp in UTC.
func (r RecordView) Time(field string) (time.Time, error) {
	return view[time.Time](r, field, "timestamp")
}

// Appointment returns an appointment.
func (r RecordView) Appointment(field string) (Appointment, error) {
	return view[Appointment](r, field, "appointment")
}

func view[T any](r RecordView, field string, kinds ...string) (T, error) {
	var nothing T
	isNull, err := r.IsNull(field)
	if err != nil {
		return nothing, err
	}
	found := r.fields[field]
	if !slices.Contains(kinds, found.kind) {
		return nothing, refuse("the field has another type")
	}
	if isNull {
		return nothing, refuse("the field is null: ask IsNull first")
	}
	value, ok := found.value.(T)
	if !ok {
		return nothing, refuse("the field has another type")
	}
	return value, nil
}
