package kubernetes

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
)

var (
	placeholder      = regexp.MustCompile(`\{\{([0-9]{1,4})\}\}`)
	namespacePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	labelValue       = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?)?$`)
	fieldEscaper     = strings.NewReplacer(`\`, `\\`, `,`, `\,`, `=`, `\=`)
)

// Namespace returns the namespace of a tenant. QueryBridge tenants may
// contain "_" and never "-"; namespaces the other way round. So no two
// tenants share a namespace.
func Namespace(tenant string) (string, error) {
	ns := strings.ReplaceAll(tenant, "_", "-")
	if strings.Contains(tenant, "-") || !namespacePattern.MatchString(ns) {
		return "", errors.New("kubernetes: the tenant has no valid namespace")
	}
	return ns, nil
}

// Bind puts the parameters into a compiled query and returns the GET request
// to send, as path and query string, and the columns to read from each item.
// Values that are not valid where they go are refused, not changed: a label
// value cannot contain the characters that separate requirements.
//
// The answer can be incomplete: if metadata.continue is set, there are more
// objects than the limit.
func Bind(text string, params []adapter.Param) (string, []OutColumn, error) {
	var doc List
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return "", nil, errors.New("kubernetes: not a compiled query")
	}
	used := 0
	fill := func(s, typ string) (string, error) {
		var failed error
		out := placeholder.ReplaceAllStringFunc(s, func(m string) string {
			n, _ := strconv.Atoi(m[2 : len(m)-2])
			used++
			if n < 1 || n > len(params) || params[n-1].Position != n {
				failed = fmt.Errorf("kubernetes: no parameter %d", n)
				return ""
			}
			p := params[n-1]
			v, ok := p.Value.(string)
			if !ok || p.Type != typ {
				failed = fmt.Errorf("kubernetes: parameter %d does not belong there", n)
				return ""
			}
			switch p.Type {
			case typeNamespace:
				ns, err := Namespace(v)
				if err != nil {
					failed = err
				}
				return ns
			case typeLabel:
				if !labelValue.MatchString(v) {
					failed = fmt.Errorf("kubernetes: parameter %d is not a valid label value, so no object can have it", n)
				}
				return v
			default:
				return fieldEscaper.Replace(v)
			}
		})
		return out, failed
	}
	path, err1 := fill(doc.Path, typeNamespace)
	labels, err2 := fill(doc.LabelSelector, typeLabel)
	fields, err3 := fill(doc.FieldSelector, typeField)
	if err := errors.Join(err1, err2, err3); err != nil {
		return "", nil, err
	}
	if used != len(params) {
		return "", nil, errors.New("kubernetes: the parameters do not fit the query")
	}
	if doc.Limit < 1 || !strings.HasPrefix(path, "/api") {
		return "", nil, errors.New("kubernetes: not a compiled query")
	}
	q := url.Values{"limit": {strconv.Itoa(doc.Limit)}}
	if labels != "" {
		q.Set("labelSelector", labels)
	}
	if fields != "" {
		q.Set("fieldSelector", fields)
	}
	return path + "?" + q.Encode(), doc.Columns, nil
}

// Row reads the output columns from one item of the answer.
func Row(item map[string]any, columns []OutColumn) []any {
	row := make([]any, len(columns))
	for i, c := range columns {
		var v any = item
		path := strings.Split(c.Field, ".")
		if c.Label != "" { // a key may contain dots
			path = []string{"metadata", "labels", c.Label}
		}
		for _, k := range path {
			m, _ := v.(map[string]any)
			v = m[k]
		}
		row[i] = v
	}
	return row
}
