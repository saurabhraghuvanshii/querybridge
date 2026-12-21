package intent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/graph"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
)

// WarnAmbiguousJoin: the query follows one of several relationships between
// the same two resources, and the question does not say which one it means.
const WarnAmbiguousJoin = "ambiguous_join"

// joinWarnings reports relationships used by a valid query for which another
// one between the same resources fits the question at least as well. The
// model was told to ask in that case; this is the check that does not
// depend on it.
func joinWarnings(g *graph.Graph, ev graph.Evidence, raw json.RawMessage) []query.Warning {
	q, issues := ir.Parse(raw)
	if len(issues) > 0 { // it was validated before
		return nil
	}
	var out []query.Warning
	seen := map[ir.Step]bool{}
	follow := func(resource string, steps []ir.Step) string {
		for _, st := range steps {
			used, others, ok := g.Siblings(resource, st)
			if !ok { // for example a relationship on the tenant column alone
				return ""
			}
			resource = used.To
			if seen[st] {
				continue
			}
			seen[st] = true
			var rivals []string
			for _, o := range others {
				if ev.Edge(o) >= ev.Edge(used) {
					rivals = append(rivals, o.Rel.ID)
				}
			}
			if len(rivals) > 0 {
				out = append(out, query.Warning{Code: WarnAmbiguousJoin, Message: fmt.Sprintf(
					"the query links %s and %s through %s; the question may as well mean %s",
					used.From, used.To, used.Rel.ID, strings.Join(rivals, " or "))})
			}
		}
		return resource
	}
	field := func(resource string, f *ir.FieldRef) {
		if f != nil {
			follow(resource, f.Via)
		}
	}
	var pred func(resource string, p *ir.Predicate)
	pred = func(resource string, p *ir.Predicate) {
		if p == nil || resource == "" {
			return
		}
		field(resource, p.Field)
		pred(resource, p.Arg)
		for _, a := range p.Args {
			pred(resource, a)
		}
		if p.Op == ir.OpExists {
			pred(follow(resource, p.Path), p.Where)
		}
	}
	for i := range q.Select {
		field(q.Resource, &q.Select[i].Field)
	}
	for i := range q.GroupBy {
		field(q.Resource, &q.GroupBy[i].Field)
	}
	for i := range q.Aggregates {
		field(q.Resource, q.Aggregates[i].Field)
	}
	for i := range q.OrderBy {
		field(q.Resource, q.OrderBy[i].Field)
	}
	pred(q.Resource, q.Where)
	return out
}
