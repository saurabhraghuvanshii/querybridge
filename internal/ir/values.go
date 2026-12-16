package ir

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // deterministic IANA zone data, independent of the host
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Type is the static type of a field, output column or value.
type Type struct {
	Category schema.Category `json:"category"`
	Array    bool            `json:"array,omitempty"`
	// Enum is the enum type ID when Category is enum.
	Enum string `json:"enum,omitempty"`
	// Nullable reports whether the operand can be NULL, including because a
	// to-one relationship on its path may have no matching row.
	Nullable bool `json:"nullable"`
}

// Resolved is a field reference bound to the effective schema.
type Resolved struct {
	// Resource is the ID of the resource that holds the column (the query's
	// resource, or the end of the Via path).
	Resource     string              `json:"resource"`
	Column       string              `json:"column"`
	Type         Type                `json:"type"`
	Capabilities schema.Capabilities `json:"capabilities"`
}

type valueKind uint8

const (
	kindString valueKind = iota + 1
	kindNumber
	kindBool
	kindRelative
)

// Value is a literal. JSON forms: string, number, boolean, or
// {"relative": {"unit": ..., "amount": ...}}. null is never a value; use
// is_null / is_not_null.
//
// Numbers are kept as their exact decimal text and never pass through
// binary floating point unless the target column is a float.
type Value struct {
	kind valueKind
	text string // string content, or number literal text
	b    bool
	rel  *Relative
}

// Relative is a point in time relative to the evaluation instant: the start
// of the current Unit in the query's time zone, plus Amount units.
// {"unit":"day","amount":0} is the start of today; {"unit":"month",
// "amount":-1} is the start of last month.
type Relative struct {
	Unit   Unit `json:"unit"`
	Amount int  `json:"amount"`
}

// StringValue, NumberValue, BoolValue and RelativeValue construct values.
func StringValue(s string) Value { return Value{kind: kindString, text: s} }

// NumberValue returns a number literal; text must be a JSON number.
func NumberValue(text string) Value { return Value{kind: kindNumber, text: text} }

// BoolValue returns a boolean literal.
func BoolValue(b bool) Value { return Value{kind: kindBool, b: b} }

// RelativeValue returns a relative time literal.
func RelativeValue(r Relative) Value { return Value{kind: kindRelative, rel: &r} }

// Kind returns "string", "number", "boolean" or "relative".
func (v Value) Kind() string {
	switch v.kind {
	case kindString:
		return "string"
	case kindNumber:
		return "number"
	case kindBool:
		return "boolean"
	case kindRelative:
		return "relative"
	}
	return ""
}

// Text returns the string content or number literal text. After Validate
// it is the canonical form for the operand's type.
func (v Value) Text() string { return v.text }

// Bool returns a boolean literal's value.
func (v Value) Bool() bool { return v.b }

// Relative returns a relative literal, or nil.
func (v Value) Relative() *Relative { return v.rel }

// MarshalJSON implements json.Marshaler.
func (v Value) MarshalJSON() ([]byte, error) {
	switch v.kind {
	case kindString:
		return json.Marshal(v.text)
	case kindNumber:
		return []byte(v.text), nil
	case kindBool:
		return json.Marshal(v.b)
	case kindRelative:
		return json.Marshal(struct {
			Relative *Relative `json:"relative"`
		}{v.rel})
	}
	return nil, errors.New("ir: empty value")
}

// LoadTimezone resolves an IANA time zone name. "Local" and the empty
// string are rejected so results never depend on the gateway host.
func LoadTimezone(name string) (*time.Location, error) {
	if name == "" || name == "Local" || len(name) > MaxTimezoneLen {
		return nil, errors.New("timezone must be an IANA name such as UTC or Europe/Berlin")
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, errors.New("timezone must be an IANA name such as UTC or Europe/Berlin")
	}
	return loc, nil
}

// Resolve returns the instant r denotes when evaluated at now in loc.
// Calendar units (day and larger) move by calendar arithmetic, so "start of
// day" stays local midnight across DST changes; minute and hour move by
// elapsed time. Weeks start on Monday.
func (r Relative) Resolve(now time.Time, loc *time.Location) time.Time {
	t := now.In(loc)
	y, mo, d := t.Date()
	switch r.Unit {
	case UnitMinute:
		return t.Truncate(time.Minute).Add(time.Duration(r.Amount) * time.Minute)
	case UnitHour:
		start := time.Date(y, mo, d, t.Hour(), 0, 0, 0, loc)
		return start.Add(time.Duration(r.Amount) * time.Hour)
	case UnitDay:
		return time.Date(y, mo, d+r.Amount, 0, 0, 0, 0, loc)
	case UnitWeek:
		back := (int(t.Weekday()) + 6) % 7 // days since Monday
		return time.Date(y, mo, d-back+7*r.Amount, 0, 0, 0, 0, loc)
	case UnitMonth:
		return time.Date(y, mo+time.Month(r.Amount), 1, 0, 0, 0, 0, loc)
	case UnitQuarter:
		q := (int(mo) - 1) / 3 * 3
		return time.Date(y, time.Month(q+1+3*r.Amount), 1, 0, 0, 0, 0, loc)
	case UnitYear:
		return time.Date(y+r.Amount, 1, 1, 0, 0, 0, 0, loc)
	}
	panic("ir: Resolve on unvalidated relative unit " + string(r.Unit))
}

var (
	reInteger  = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	reDecimal  = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)
	reUUID     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reInterval = regexp.MustCompile(`^-?P(?:([0-9]{1,6})Y)?(?:([0-9]{1,6})M)?(?:([0-9]{1,6})W)?(?:([0-9]{1,6})D)?` +
		`(?:T(?:([0-9]{1,6})H)?(?:([0-9]{1,6})M)?(?:([0-9]{1,6}(?:\.[0-9]{1,6})?)S)?)?$`)
	reTimestamp   = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?$`)
	reTimestampTZ = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?(Z|[+-][0-9]{2}:[0-9]{2})$`)
	reTime        = regexp.MustCompile(`^[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?$`)
)

const (
	layoutTimestamp = "2006-01-02T15:04:05.999999"
	layoutTZ        = "2006-01-02T15:04:05.999999Z07:00"
	layoutTime      = "15:04:05.999999"
)

// typeError is a value/operand mismatch found while typing a literal.
type typeError struct{ code, msg string }

// relativeUnits lists the units a relative literal may use per category.
func relativeAllowed(c schema.Category, u Unit) bool {
	switch c {
	case schema.CategoryDate:
		return u == UnitDay || u == UnitWeek || u == UnitMonth || u == UnitQuarter || u == UnitYear
	case schema.CategoryTimestamp, schema.CategoryTimestampTZ:
		return validUnit(u)
	}
	return false
}

func validUnit(u Unit) bool {
	switch u {
	case UnitMinute, UnitHour, UnitDay, UnitWeek, UnitMonth, UnitQuarter, UnitYear:
		return true
	}
	return false
}

// typeValue checks v against t and rewrites it to the canonical form for t.
// enumValues lists the allowed labels when t is an enum.
func typeValue(v *Value, t Type, enumValues []string) *typeError {
	mismatch := func(want string) *typeError {
		return &typeError{CodeTypeMismatch, "expected " + want + " for a " + string(t.Category) + " operand"}
	}
	invalid := func(msg string) *typeError { return &typeError{CodeInvalidValue, msg} }
	if v.kind == kindRelative {
		if !relativeAllowed(t.Category, v.rel.Unit) {
			if t.Category == schema.CategoryDate {
				return invalid("relative unit for a date operand must be day, week, month, quarter or year")
			}
			return mismatch("a non-relative literal")
		}
		return nil
	}
	switch t.Category {
	case schema.CategoryInteger:
		if v.kind != kindNumber || !reInteger.MatchString(v.text) {
			return mismatch("an integer number")
		}
		n, err := strconv.ParseInt(v.text, 10, 64)
		if err != nil {
			return &typeError{CodeOutOfRange, "integer does not fit in 64 bits"}
		}
		v.text = strconv.FormatInt(n, 10)
	case schema.CategoryDecimal:
		if v.kind != kindNumber && v.kind != kindString {
			return mismatch("a decimal string such as \"12.50\"")
		}
		if !reDecimal.MatchString(v.text) {
			if v.kind == kindNumber {
				return invalid("decimal numbers must be written without exponent; use a string such as \"12.50\"")
			}
			return invalid("decimal must look like -123.45")
		}
		if len(strings.Trim(strings.ReplaceAll(v.text, ".", ""), "-")) > MaxDecimalDigits {
			return &typeError{CodeOutOfRange, "decimal has too many digits"}
		}
		if strings.Trim(v.text, "-0.") == "" { // -0, -0.00 -> 0, 0.00
			v.text = strings.TrimPrefix(v.text, "-")
		}
		v.kind = kindString // canonical: exact decimal text as a JSON string
	case schema.CategoryFloat:
		if v.kind != kindNumber {
			return mismatch("a number")
		}
		f, err := strconv.ParseFloat(v.text, 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return &typeError{CodeOutOfRange, "number is out of range for a float"}
		}
		v.text = strconv.FormatFloat(f, 'g', -1, 64)
	case schema.CategoryText:
		if v.kind != kindString {
			return mismatch("a string")
		}
		if msg := checkText(v.text); msg != "" {
			return invalid(msg)
		}
	case schema.CategoryBoolean:
		if v.kind != kindBool {
			return mismatch("true or false")
		}
	case schema.CategoryDate:
		if v.kind != kindString {
			return mismatch("a date string YYYY-MM-DD")
		}
		d, err := time.Parse(time.DateOnly, v.text)
		if err != nil || len(v.text) != len(time.DateOnly) {
			return invalid("date must be a valid YYYY-MM-DD")
		}
		v.text = d.Format(time.DateOnly)
	case schema.CategoryTimestamp:
		if v.kind != kindString {
			return mismatch("a timestamp string YYYY-MM-DDTHH:MM:SS without offset")
		}
		ts, err := time.Parse(layoutTimestamp, v.text)
		if err != nil || !reTimestamp.MatchString(v.text) {
			return invalid("timestamp must be a valid YYYY-MM-DDTHH:MM:SS[.ffffff] without offset")
		}
		v.text = ts.Format(layoutTimestamp)
	case schema.CategoryTimestampTZ:
		if v.kind != kindString {
			return mismatch("an RFC 3339 timestamp with offset")
		}
		ts, err := time.Parse(time.RFC3339Nano, v.text)
		if err != nil || !reTimestampTZ.MatchString(v.text) {
			return invalid("timestamp must be RFC 3339 with an explicit offset, at most microsecond precision")
		}
		v.text = ts.UTC().Format(layoutTZ)
	case schema.CategoryTime:
		if v.kind != kindString {
			return mismatch("a time string HH:MM:SS")
		}
		tm, err := time.Parse(layoutTime, v.text)
		if err != nil || !reTime.MatchString(v.text) {
			return invalid("time must be a valid HH:MM:SS[.ffffff]")
		}
		v.text = tm.Format(layoutTime)
	case schema.CategoryInterval:
		if v.kind != kindString {
			return mismatch("an ISO 8601 duration string such as P1DT2H")
		}
		up := strings.ToUpper(v.text)
		body := strings.TrimPrefix(up, "-")
		if !reInterval.MatchString(up) || body == "P" || strings.HasSuffix(body, "T") {
			return invalid("interval must be an ISO 8601 duration such as P1Y2M, P3D or PT1H30M")
		}
		v.text = up
	case schema.CategoryUUID:
		if v.kind != kindString || !reUUID.MatchString(v.text) {
			return mismatch("a UUID string")
		}
		v.text = strings.ToLower(v.text)
	case schema.CategoryEnum:
		if v.kind != kindString {
			return mismatch("one of the enum's labels")
		}
		for _, e := range enumValues {
			if e == v.text {
				return nil
			}
		}
		return invalid("value is not a label of enum " + t.Enum)
	default:
		return &typeError{CodeOpNotSupported, "values cannot be compared with a " + string(t.Category) + " operand"}
	}
	return nil
}

// checkText validates a text literal. NUL is rejected because PostgreSQL
// text cannot contain it.
func checkText(s string) string {
	if !utf8.ValidString(s) {
		return "text must be valid UTF-8"
	}
	if utf8.RuneCountInString(s) > MaxTextValue {
		return "text is longer than " + strconv.Itoa(MaxTextValue) + " characters"
	}
	if strings.ContainsRune(s, 0) {
		return "text must not contain NUL characters"
	}
	return ""
}
