// Package kubernetes is a prototype of an adapter that compiles row queries
// to list requests of the Kubernetes API:
//
//	{"path":"/api/v1/namespaces/{{1}}/pods","label_selector":"app={{2}}",
//	 "field_selector":"status.phase={{3}}","limit":20,"columns":[...]}
//
// The tenant is the namespace, so it only fits clusters in which one
// namespace belongs to exactly one tenant. A host sends the request with
// Bind; the gateway itself does not execute it.
//
// It has been tested against package standin only, never against a cluster.
package kubernetes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
)

// Column says where the value of a column is in an object. Exactly one of
// Label and Field is set.
type Column struct {
	// Label is a label key, such as app.kubernetes.io/name.
	Label string `json:"label,omitempty"`
	// Field is a path of object keys, such as status.phase.
	Field string `json:"field,omitempty"`
	// Selectable: the API server supports Field in field selectors. That
	// depends on the resource type; for pods it includes status.phase.
	// metadata.name and metadata.namespace always are.
	Selectable bool `json:"selectable,omitempty"`
}

// Resource says how a resource of the registered schema is listed.
type Resource struct {
	APIVersion string            `json:"api_version"` // v1 or group/version
	Plural     string            `json:"plural"`
	Columns    map[string]Column `json:"columns"`
}

const (
	nameField      = "metadata.name"
	namespaceField = "metadata.namespace"
)

var (
	versionPattern = regexp.MustCompile(`^(v[0-9][a-z0-9]*|[a-z0-9]([a-z0-9.-]*[a-z0-9])?/v[0-9][a-z0-9]*)$`)
	pluralPattern  = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
	labelPattern   = regexp.MustCompile(`^([a-z0-9]([a-z0-9.-]*[a-z0-9])?/)?[A-Za-z0-9]([A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)
	fieldPattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(\.[A-Za-z][A-Za-z0-9]*)*$`)
)

// Adapter serves datasources of kind "kubernetes".
type Adapter struct{ resources map[string]Resource }

// New returns an adapter for the given resources, by resource ID of the
// registered schema. It refuses Secrets under any API version.
func New(resources map[string]Resource) (*Adapter, error) {
	var errs []error
	a := &Adapter{resources: map[string]Resource{}}
	for _, id := range slices.Sorted(maps.Keys(resources)) {
		r := resources[id]
		bad := func(format string, args ...any) {
			errs = append(errs, fmt.Errorf("kubernetes: %s: %s", id, fmt.Sprintf(format, args...)))
		}
		if !versionPattern.MatchString(r.APIVersion) || !pluralPattern.MatchString(r.Plural) {
			bad("invalid api version or plural")
		}
		if r.Plural == "secrets" {
			bad("secrets cannot be queried")
		}
		for _, name := range slices.Sorted(maps.Keys(r.Columns)) {
			switch c := r.Columns[name]; {
			case (c.Label == "") == (c.Field == ""):
				bad("column %s needs a label or a field", name)
			case c.Label != "" && (!labelPattern.MatchString(c.Label) || c.Selectable):
				bad("column %s: invalid label", name)
			case c.Field != "" && !fieldPattern.MatchString(c.Field):
				bad("column %s: invalid field", name)
			}
		}
		r.Columns = maps.Clone(r.Columns)
		a.resources[id] = r
	}
	if len(resources) == 0 {
		errs = append(errs, errors.New("kubernetes: no resources"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return a, nil
}

// selectorOps are what label selectors can express. Field selectors can do
// less, which Compile checks: a manifest describes types, not columns.
var selectorOps = []adapter.Op{adapter.OpEq, adapter.OpNe, adapter.OpIn, adapter.OpNotIn, adapter.OpIsNull, adapter.OpIsNotNull}

// Manifest implements adapter.Adapter. There is no "or", no sorting, no
// paging and no aggregate, because the API has none.
func (*Adapter) Manifest() adapter.Manifest {
	return adapter.Manifest{
		Kind: "kubernetes", Version: "0.1.0",
		Interface: adapter.InterfaceVersion, IRVersion: adapter.IRVersion,
		Dialect: "kubernetes-list/1", Placeholder: "{{{n}}}",
		Capabilities: adapter.Capabilities{
			TenantScope: true, Rows: true,
			Logic: []adapter.Op{adapter.OpAnd},
			Types: []adapter.TypeSupport{
				{Category: adapter.CategoryText, Operators: selectorOps},
				{Category: adapter.CategoryEnum, Operators: selectorOps},
				{Category: adapter.CategoryInteger},
				{Category: adapter.CategoryBoolean},
				{Category: adapter.CategoryTimestampTZ},
			},
		},
	}
}

// List is the document in Output.Text. The selectors and the path contain
// {{n}} where parameter n goes.
type List struct {
	Path          string      `json:"path"`
	LabelSelector string      `json:"label_selector,omitempty"`
	FieldSelector string      `json:"field_selector,omitempty"`
	Limit         int         `json:"limit"`
	Columns       []OutColumn `json:"columns"`
}

// OutColumn is an output column. A label or field that an object lacks is
// null.
type OutColumn struct {
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	Field string `json:"field,omitempty"`
}

// Parameter types. They tell Bind where a value goes.
const (
	typeNamespace = "namespace"
	typeLabel     = "label"
	typeField     = "field"
)

// Compile implements adapter.Adapter.
func (a *Adapter) Compile(ctx context.Context, req adapter.Request) (*adapter.Output, error) {
	if err := adapter.Preflight(ctx, a.Manifest(), req); err != nil {
		return nil, err
	}
	q := req.Query
	// The tenant comes first: whether a resource is mapped must not matter
	// for a query that may not be asked.
	if err := req.Schema.CheckTextTenant(req.Tenant, q.Resource, "/resource"); err != nil {
		return nil, err
	}
	res, ok := a.resources[q.Resource]
	if !ok {
		return nil, refuse("/resource", "have no mapping for "+q.Resource)
	}
	c := &compiler{res: res}
	doc := List{Limit: q.Limit}

	prefix := "/apis/"
	if !strings.Contains(res.APIVersion, "/") {
		prefix = "/api/"
	}
	doc.Path = prefix + res.APIVersion + "/"
	if t := req.Tenant; t != nil {
		if res.Columns[t.Column].Field != namespaceField {
			return nil, &adapter.Error{Path: "/resource", Code: adapter.CodeTenantScope,
				Message: `the tenant column "` + t.Column + `" of ` + q.Resource + " is not the namespace"}
		}
		doc.Path += "namespaces/" + c.bind(typeNamespace, t.Value) + "/"
	}
	doc.Path += res.Plural

	for i, s := range q.Select {
		m, err := c.column(s.Field.Column, "/select/"+strconv.Itoa(i)+"/field/column")
		if err != nil {
			return nil, err
		}
		name := s.As
		if name == "" {
			name = s.Field.Column
		}
		doc.Columns = append(doc.Columns, OutColumn{Name: name, Label: m.Label, Field: m.Field})
	}
	if q.Where != nil {
		if err := c.condition(q.Where, "/where"); err != nil {
			return nil, err
		}
	}
	doc.LabelSelector, doc.FieldSelector = strings.Join(c.labels, ","), strings.Join(c.fields, ",")

	var text bytes.Buffer
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return &adapter.Output{Text: string(bytes.TrimSpace(text.Bytes())), Params: c.params}, nil
}

type compiler struct {
	res            Resource
	params         []adapter.Param
	labels, fields []string // requirements, all of which must hold
}

// bind is the only way a value enters the output.
func (c *compiler) bind(typ, value string) string {
	n := len(c.params) + 1
	c.params = append(c.params, adapter.Param{Position: n, Type: typ, Value: value})
	return "{{" + strconv.Itoa(n) + "}}"
}

func (c *compiler) column(name, path string) (Column, error) {
	m, ok := c.res.Columns[name]
	if !ok {
		return m, refuse(path, "have no mapping for column "+name)
	}
	return m, nil
}

func (c *compiler) condition(p *adapter.Predicate, path string) error {
	if p.Op == adapter.OpAnd {
		for i, arg := range p.Args {
			if err := c.condition(arg, path+"/args/"+strconv.Itoa(i)); err != nil {
				return err
			}
		}
		return nil
	}
	m, err := c.column(p.Field.Column, path+"/field/column")
	if err != nil {
		return err
	}
	if m.Label == "" {
		return c.field(p, m, path)
	}
	switch p.Op {
	case adapter.OpEq:
		c.labels = append(c.labels, m.Label+"="+c.bind(typeLabel, p.Value.Text()))
	case adapter.OpNe:
		// "!=" and "notin" also match objects without the label. In the IR a
		// comparison with a missing value is never true.
		c.labels = append(c.labels, m.Label, m.Label+"!="+c.bind(typeLabel, p.Value.Text()))
	case adapter.OpIn, adapter.OpNotIn:
		values := make([]string, len(p.Values))
		for i := range p.Values {
			values[i] = c.bind(typeLabel, p.Values[i].Text())
		}
		word := " in ("
		if p.Op == adapter.OpNotIn {
			c.labels = append(c.labels, m.Label)
			word = " notin ("
		}
		c.labels = append(c.labels, m.Label+word+strings.Join(values, ",")+")")
	case adapter.OpIsNull:
		c.labels = append(c.labels, "!"+m.Label)
	case adapter.OpIsNotNull:
		c.labels = append(c.labels, m.Label)
	}
	return nil
}

// field adds a requirement to the field selector, which only has "=" and
// "!=" and treats a missing field as "".
func (c *compiler) field(p *adapter.Predicate, m Column, path string) error {
	if !m.Selectable && m.Field != nameField && m.Field != namespaceField {
		return refuse(path+"/field/column", "cannot filter by "+m.Field)
	}
	if p.Op != adapter.OpEq && p.Op != adapter.OpNe {
		return refuse(path+"/op", "only support eq and ne for "+m.Field)
	}
	if p.Value.Text() == "" || p.Op == adapter.OpNe && p.OperandType().Nullable {
		return refuse(path+"/op", "cannot tell a missing "+m.Field+" from an empty one")
	}
	op := "="
	if p.Op == adapter.OpNe {
		op = "!="
	}
	c.fields = append(c.fields, m.Field+op+c.bind(typeField, p.Value.Text()))
	return nil
}

func refuse(path, what string) error {
	return &adapter.Error{Path: path, Code: adapter.CodeUnsupported, Message: "kubernetes datasources " + what}
}
