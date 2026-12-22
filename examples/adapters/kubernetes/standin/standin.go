// Package standin imitates the list endpoint of the Kubernetes API over
// synthetic objects, for the tests of package kubernetes and the domain demo.
// It follows the public API documentation: which selectors exist, how they
// treat missing labels, and which fields can be selected. It does not import
// the adapter, and it is not a Kubernetes API server.
package standin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Object is one Kubernetes object.
type Object = map[string]any

// Cluster is a handler; the keys are list paths without a namespace, such as
// /api/v1/pods.
type Cluster struct {
	Objects map[string][]Object
	// Requests are the request URIs it has seen. Not safe for concurrent use.
	Requests []string
}

// selectable are the fields that can be selected, besides the name and the
// namespace.
var selectable = map[string][]string{"/api/v1/pods": {"status.phase", "spec.nodeName"}}

func pod(ns, name, phase, node string, labels map[string]any) Object {
	return Object{"metadata": Object{"namespace": ns, "name": name, "labels": labels, "creationTimestamp": "2026-06-01T08:00:00Z"},
		"spec": Object{"nodeName": node}, "status": Object{"phase": phase}}
}

func deployment(ns, name string, replicas int, labels map[string]any) Object {
	return Object{"metadata": Object{"namespace": ns, "name": name, "labels": labels, "creationTimestamp": "2026-05-20T08:00:00Z"},
		"spec": Object{"replicas": replicas}, "status": Object{}}
}

// New returns a cluster with the objects of two tenants.
func New() *Cluster {
	const a, b = "alpha-outfitters", "beta-books"
	return &Cluster{Objects: map[string][]Object{
		"/api/v1/pods": {
			pod(a, "web-1", "Running", "node-1", map[string]any{"app": "web", "tier": "frontend"}),
			pod(a, "web-2", "Pending", "node-2", map[string]any{"app": "web", "tier": "frontend"}),
			pod(a, "worker-1", "Failed", "node-1", map[string]any{"app": "worker", "tier": ""}),
			pod(a, "debug", "Running", "node-2", map[string]any{"app": "debug"}), // no tier
			pod(b, "web-1", "Running", "node-1", map[string]any{"app": "web", "tier": "frontend"}),
			pod(b, "secret-project", "Failed", "node-2", map[string]any{"app": "worker", "tier": "backend"}),
		},
		"/apis/apps/v1/deployments": {
			deployment(a, "web", 2, map[string]any{"app": "web"}),
			deployment(a, "worker", 1, map[string]any{"app": "worker"}),
			deployment(b, "web", 5, map[string]any{"app": "web"}),
		},
	}}
}

func (c *Cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.Requests = append(c.Requests, r.URL.RequestURI())
	fail := func(status int, format string, args ...any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(Object{"kind": "Status", "status": "Failure", "message": fmt.Sprintf(format, args...)})
	}
	if r.Method != http.MethodGet {
		fail(http.StatusForbidden, "this account may only list")
		return
	}
	path, namespace := r.URL.Path, ""
	if before, after, ok := strings.Cut(path, "/namespaces/"); ok {
		ns, rest, _ := strings.Cut(after, "/")
		namespace, path = ns, before+"/"+rest
	}
	all, ok := c.Objects[path]
	if !ok {
		fail(http.StatusNotFound, "the server could not find the requested resource")
		return
	}
	q := r.URL.Query()
	labels, err := labelSelector(q.Get("labelSelector"))
	if err != nil {
		fail(http.StatusBadRequest, "%v", err)
		return
	}
	fields, err := fieldSelector(q.Get("fieldSelector"), selectable[path])
	if err != nil {
		fail(http.StatusBadRequest, "%v", err)
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	items, meta := []Object{}, Object{}
	for _, o := range all {
		if namespace != "" && text(o, "metadata.namespace") != namespace || !labels(o) || !fields(o) {
			continue
		}
		if limit > 0 && len(items) == limit {
			meta["continue"] = "more"
			break
		}
		items = append(items, o)
	}
	_ = json.NewEncoder(w).Encode(Object{"kind": "List", "metadata": meta, "items": items})
}

// text returns a field, or "" if it is missing, as field selectors see it.
func text(o Object, path string) string {
	var v any = o
	for k := range strings.SplitSeq(path, ".") {
		m, _ := v.(Object)
		v = m[k]
	}
	s, _ := v.(string)
	return s
}

const (
	key   = `[A-Za-z0-9./_-]+`
	value = `[A-Za-z0-9_.-]*`
)

var (
	requirement = regexp.MustCompile(`^(?:(!?)(` + key + `)|(` + key + `)(=|==|!=)(` + value + `)|(` + key + `) (in|notin) \((` + value + `(?:,` + value + `)*)\))(?:,|$)`)
	fieldTerm   = regexp.MustCompile(`^((?:[^\\,=!]|\\[\\,=])+)(!=|==|=)((?:[^\\,=]|\\[\\,=])*)(?:,|$)`)
	unescape    = strings.NewReplacer(`\\`, `\`, `\,`, `,`, `\=`, `=`)
)

func labelSelector(s string) (func(Object) bool, error) {
	var tests []func(map[string]any) bool
	for s != "" {
		m := requirement.FindStringSubmatch(s)
		if m == nil {
			return nil, fmt.Errorf("unable to parse requirement: %q", s)
		}
		s = s[len(m[0]):]
		switch {
		case m[2] != "":
			tests = append(tests, func(l map[string]any) bool { _, has := l[m[2]]; return has == (m[1] == "") })
		case m[3] != "":
			tests = append(tests, func(l map[string]any) bool { v, has := l[m[3]]; return (has && v == m[5]) == (m[4] != "!=") })
		default:
			values := strings.Split(m[8], ",")
			tests = append(tests, func(l map[string]any) bool {
				v, has := l[m[6]].(string)
				return (has && slices.Contains(values, v)) == (m[7] == "in")
			})
		}
	}
	return func(o Object) bool {
		labels, _ := o["metadata"].(Object)["labels"].(map[string]any)
		return !slices.ContainsFunc(tests, func(f func(map[string]any) bool) bool { return !f(labels) })
	}, nil
}

func fieldSelector(s string, allowed []string) (func(Object) bool, error) {
	var tests []func(Object) bool
	for s != "" {
		m := fieldTerm.FindStringSubmatch(s)
		if m == nil {
			return nil, fmt.Errorf("invalid field selector: %q", s)
		}
		s = s[len(m[0]):]
		if m[1] != "metadata.name" && m[1] != "metadata.namespace" && !slices.Contains(allowed, m[1]) {
			return nil, fmt.Errorf("field label not supported: %s", m[1])
		}
		want := unescape.Replace(m[3])
		tests = append(tests, func(o Object) bool { return (text(o, m[1]) == want) == (m[2] != "!=") })
	}
	return func(o Object) bool {
		return !slices.ContainsFunc(tests, func(f func(Object) bool) bool { return !f(o) })
	}, nil
}
