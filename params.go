package lobsterdb

import (
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const (
	maxParams    = 1000
	maxListItems = 10_000
)

// Param is a value of [Query.Params] whose type Go cannot tell. Make it with [Money], [Link] or [Choice].
type Param struct {
	kind   string
	value  any
	reason string
}

func (Param) summary() string { return "Param" }

// Format hides the value.
func (p Param) Format(f fmt.State, _ rune) { hidden(f, p.summary()) }

// LogValue hides the value in log/slog.
func (p Param) LogValue() slog.Value { return slog.StringValue(p.summary()) }

// Money is an amount in a currency such as "EUR", for a field of the type money.
func Money(currency string, amount Decimal) Param {
	isCode := len(currency) == 3 && strings.Trim(currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == ""
	if !isCode {
		return Param{reason: "a currency has three capital letters, such as EUR"}
	}
	return Param{kind: "money " + currency, value: amount.String()}
}

// Link is a record of a collection, for a field that links to it.
func Link(collection string, id int64) Param {
	if !isPlain(collection) || id <= 0 {
		return Param{reason: "a link needs a collection and an id"}
	}
	return Param{kind: "link " + collection, value: fmt.Sprint(id)}
}

// Choice is one of the choices of a field. A string works too, when the field tells the type.
func Choice(name string) Param { return Param{kind: "choice", value: name} }

func encodeParams(params map[string]any) (map[string]any, error) {
	if len(params) > maxParams {
		return nil, refuse("a query can have at most 1000 parameters")
	}
	encoded := make(map[string]any, len(params))
	for name, value := range params {
		if !isPlain(name) || name[0] == '$' {
			return nil, refuse("the name of a parameter is empty, too long or starts with $")
		}
		list, isList := listOfParams(value)
		if !isList {
			one, err := encodeParam(value)
			if err != nil {
				return nil, err
			}
			encoded[name] = one
			continue
		}
		if len(list) > maxListItems {
			return nil, refuse("a list can have at most 10,000 values")
		}
		for i := range list {
			one, err := encodeParam(list[i])
			if err != nil {
				return nil, err
			}
			list[i] = one
		}
		encoded[name] = list
	}
	return encoded, nil
}

// listOfParams returns a copy.
func listOfParams(value any) ([]any, bool) {
	switch v := value.(type) {
	case []any:
		return append([]any{}, v...), true
	case []string:
		return anyList(v), true
	case []int64:
		return anyList(v), true
	default:
		return nil, false
	}
}

func anyList[T any](values []T) []any {
	list := make([]any, len(values))
	for i, value := range values {
		list[i] = value
	}
	return list
}

func encodeParam(value any) (any, error) {
	kind := ""
	switch v := value.(type) {
	case nil, bool, string, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return encodeValue(v, 0)
	case Param:
		if v.reason != "" {
			return nil, refuse(v.reason)
		}
		if v.kind == "" {
			return nil, refuse("a Param comes from Money, Link or Choice")
		}
		return map[string]any{"type": v.kind, "value": v.value}, nil
	case float32, float64:
		kind = "float"
	case Decimal:
		kind = "decimal"
	case Date:
		kind = "date"
	case time.Time:
		kind = "timestamp"
	case Appointment:
		kind = "appointment"
	default:
		return nil, refuse(fmt.Sprintf("a parameter cannot have the type %T", value))
	}
	encoded, err := encodeValue(value, 0)
	if err != nil {
		return nil, err
	}
	return map[string]any{"type": kind, "value": encoded}, nil
}
