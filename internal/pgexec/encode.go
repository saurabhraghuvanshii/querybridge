package pgexec

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// maxSafeInteger is the largest integer a JavaScript number holds exactly.
const maxSafeInteger = 1<<53 - 1

// encodeParams writes parameters as PostgreSQL text. The compiler casts each
// placeholder to its type, so the server knows how to read it.
func encodeParams(params []adapter.Param) ([][]byte, error) {
	out := make([][]byte, len(params))
	for i, p := range params {
		switch v := p.Value.(type) {
		case string:
			out[i] = []byte(v)
		case int64:
			out[i] = strconv.AppendInt(nil, v, 10)
		case float64:
			out[i] = strconv.AppendFloat(nil, v, 'g', -1, 64)
		case bool:
			out[i] = strconv.AppendBool(nil, v)
		default:
			return nil, fmt.Errorf("pgexec: parameter %d has type %T", p.Position, v)
		}
	}
	return out, nil
}

// encodeRow turns a row in PostgreSQL's text format, under outputSettings,
// into a JSON array without losing anything.
func encodeRow(cols []adapter.Column, values [][]byte) ([]byte, error) {
	if len(values) != len(cols) {
		return nil, errors.New("pgexec: the result has other columns than the query")
	}
	out := []byte{'['}
	for i, v := range values {
		if i > 0 {
			out = append(out, ',')
		}
		var err error
		switch {
		case v == nil:
			out = append(out, "null"...)
		case !utf8.Valid(v):
			return nil, errors.New("pgexec: text is not UTF-8")
		// The separator between elements depends on the type, and is only
		// known for the types the IR knows.
		case cols[i].Type.Array && cols[i].Type.Category != schema.CategoryOther:
			out, err = appendArray(out, cols[i].Type.Category, string(v))
		default:
			out = appendValue(out, cols[i].Type.Category, string(v))
		}
		if err != nil {
			return nil, err
		}
	}
	return append(out, ']'), nil
}

func appendValue(out []byte, c schema.Category, v string) []byte {
	switch c {
	case schema.CategoryInteger:
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= -maxSafeInteger && n <= maxSafeInteger {
			return append(out, v...)
		}
	case schema.CategoryFloat:
		switch v {
		case "NaN", "Infinity", "-Infinity":
		default:
			return append(out, v...)
		}
	case schema.CategoryBoolean:
		return strconv.AppendBool(out, v == "t")
	case schema.CategoryTimestamp, schema.CategoryTimestampTZ:
		// "infinity" and years BC have no RFC 3339 form and stay as they are.
		if v != "" && v[0] >= '0' && v[0] <= '9' && !strings.HasSuffix(v, " BC") {
			v = strings.Replace(v, " ", "T", 1)
			if utc, ok := strings.CutSuffix(v, "+00"); ok {
				v = utc + "Z"
			}
		}
	}
	s, _ := json.Marshal(v) // cannot fail for a string
	return append(out, s...)
}

var errArray = errors.New("pgexec: malformed array")

// appendArray converts an array literal such as {1,NULL,"a \"b\""} or, with
// dimensions, [0:1]={{1,2},{3,4}}.
func appendArray(out []byte, c schema.Category, v string) ([]byte, error) {
	if strings.HasPrefix(v, "[") {
		_, after, ok := strings.Cut(v, "=")
		if !ok {
			return nil, errArray
		}
		v = after
	}
	depth := 0
	for i := 0; i < len(v); {
		switch v[i] {
		case '{':
			depth++
			out = append(out, '[')
			i++
		case '}':
			depth--
			out = append(out, ']')
			i++
		case ',':
			out = append(out, ',')
			i++
		case '"':
			var b strings.Builder
			for i++; i < len(v) && v[i] != '"'; i++ {
				if v[i] == '\\' {
					i++
				}
				if i < len(v) {
					b.WriteByte(v[i])
				}
			}
			if i >= len(v) {
				return nil, errArray
			}
			out = appendValue(out, c, b.String())
			i++
		default:
			n := strings.IndexAny(v[i:], ",}")
			if n < 0 {
				return nil, errArray
			}
			if e := v[i : i+n]; e == "NULL" {
				out = append(out, "null"...)
			} else {
				out = appendValue(out, c, e)
			}
			i += n
		}
	}
	if depth != 0 || !strings.HasPrefix(v, "{") {
		return nil, errArray
	}
	return out, nil
}
