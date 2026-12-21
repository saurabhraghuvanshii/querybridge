package mongodb

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
)

// obj is a JSON object with a fixed key order, which matters to MongoDB
// ($sort keys, for example).
type obj []kv

type kv struct {
	k string
	v any
}

// MarshalJSON implements json.Marshaler.
func (o obj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, e := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(encode(e.k))
		b.WriteByte(':')
		b.Write(encode(e.v))
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// encode is json.Marshal without HTML escaping, for readable operators.
func encode(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil { // only plain data: cannot happen
		panic(err)
	}
	return bytes.TrimSpace(b.Bytes())
}

func render(o obj) string { return string(encode(o)) }

// op builds {name: arg} for one argument and {name: [args...]} for more.
func op(name string, args ...any) obj {
	if len(args) == 1 {
		return obj{{name, args[0]}}
	}
	return obj{{name, args}}
}

// notNull is true unless e is null or missing: both sort below every value.
func notNull(e any) any { return op("$gt", e, nil) }

// orNull turns a missing field into null.
func orNull(e any) any { return op("$ifNull", e, nil) }

// Bind combines a compiled query with its parameters into the aggregate
// command to run on the returned database, as MongoDB Extended JSON v2.
//
// Every value is wrapped in $literal. This is a security requirement: "let"
// values are expressions, so without it a text value such as "$email" would
// be read as a field of the document, not as text.
func Bind(text string, params []adapter.Param) (database string, command []byte, err error) {
	var q struct {
		Database   string          `json:"database"`
		Collection string          `json:"collection"`
		Pipeline   json.RawMessage `json:"pipeline"`
	}
	if err := json.Unmarshal([]byte(text), &q); err != nil {
		return "", nil, fmt.Errorf("mongodb: not a compiled query: %w", err)
	}
	if q.Database == "" || q.Collection == "" || len(q.Pipeline) == 0 {
		return "", nil, errors.New("mongodb: not a compiled query")
	}
	let := obj{}
	for _, p := range params {
		v, err := extended(p)
		if err != nil {
			return "", nil, err
		}
		let = append(let, kv{"p" + strconv.Itoa(p.Position), op("$literal", v)})
	}
	cmd := obj{{"aggregate", q.Collection}, {"pipeline", q.Pipeline}, {"let", let}, {"cursor", obj{}}}
	return q.Database, encode(cmd), nil
}

// extended encodes one parameter value as Extended JSON.
func extended(p adapter.Param) (any, error) {
	switch v := p.Value.(type) {
	case string:
		switch p.Type {
		case "string":
			return v, nil
		case "decimal":
			return obj{{"$numberDecimal", v}}, nil
		case "date":
			return obj{{"$date", v}}, nil
		}
	case int64:
		if p.Type == "long" {
			return obj{{"$numberLong", strconv.FormatInt(v, 10)}}, nil
		}
	case float64:
		if p.Type == "double" && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return obj{{"$numberDouble", strconv.FormatFloat(v, 'g', -1, 64)}}, nil
		}
	case bool:
		if p.Type == "bool" {
			return v, nil
		}
	}
	return nil, fmt.Errorf("mongodb: parameter %d: %T is not a %s", p.Position, p.Value, p.Type)
}
