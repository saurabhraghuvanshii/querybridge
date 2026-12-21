package retrieval

import (
	"slices"

	"github.com/saurabhraghuvanshii/querybridge/internal/graph"
)

// Graph expansion. Search finds tables whose words match the question; the
// tables that connect them, and the ones their keys point at, are usually
// not named. Expand adds both.
const (
	maxSeeds        = 5   // search results that are connected to each other
	maxConnectHops  = 4   // longest connection between two seeds
	pathSlack       = 1.0 // a path this much costlier than the best is still an alternative
	maxAlternatives = 2   // paths kept per connection
	lookupSeeds     = 3   // search results whose referenced tables are added
	maxAnchors      = 4   // resources Connections reports on
)

// Connection is how two resources can be joined, best path first.
type Connection struct {
	From, To string
	Paths    []graph.Ranked
	// Ambiguous: the question gives no reason to prefer the first path over
	// the second.
	Ambiguous bool
}

// Evidence returns how the question supports resources and relationships.
// A resource counts by its search score; a relationship by the share of its
// key's words ("approved_by") that occur in the question. The tenant column
// says nothing about meaning and is ignored.
func (res *Result) Evidence(question string, tenantColumn *string) graph.Evidence {
	var best float64
	for _, r := range res.Resources {
		best = max(best, r.Score)
	}
	scores := make(map[string]float64, len(res.Resources))
	for _, r := range res.Resources {
		scores[r.ID] = r.Score / best
		if r.Exact {
			scores[r.ID] = 1
		}
	}
	asked := map[string]bool{}
	for _, t := range content(tokens(question)) {
		asked[t] = true
	}
	return graph.Evidence{
		Resource: func(id string) float64 { return scores[id] },
		Edge: func(e graph.Edge) float64 {
			label := map[string]bool{}
			for _, c := range e.Rel.From.Columns {
				if tenantColumn != nil && c == *tenantColumn {
					continue
				}
				for _, t := range content(tokens(c)) {
					if t != "id" {
						label[t] = true
					}
				}
			}
			// Descriptions add evidence but never dilute it, and naming the
			// two tables is not evidence for one link between them.
			ends := tokens(lastPart(e.From) + " " + lastPart(e.To))
			for _, t := range content(tokens(e.Rel.Description)) {
				if asked[t] && !slices.Contains(ends, t) {
					label[t] = true
				}
			}
			if len(label) == 0 {
				return 0
			}
			hit := 0
			for t := range label {
				if asked[t] {
					hit++
				}
			}
			return float64(hit) / float64(len(label))
		},
	}
}

func connect(g *graph.Graph, from, to string, ev graph.Evidence) (Connection, bool) {
	paths := g.Paths(from, to, maxConnectHops, ev)
	if len(paths) == 0 {
		return Connection{}, false
	}
	c := Connection{From: from, To: to}
	for _, p := range paths[:min(len(paths), maxAlternatives)] {
		if p.Cost <= paths[0].Cost+pathSlack {
			c.Paths = append(c.Paths, p)
		}
	}
	c.Ambiguous = len(c.Paths) > 1 && c.Paths[1].Cost-c.Paths[0].Cost < 1e-9
	return c, true
}

// Expand returns res with its resources reordered and extended so that the
// best n are joinable: after each of the leading search results come the
// tables that connect it to the ones before it, then the tables its foreign
// keys point at (names and labels of what it refers to). Further search
// results follow, then tables two keys away. Every resource of res is kept, so n alone decides how
// much is shown.
//
// Only connections that cannot repeat rows are added. Tables related
// through nothing but a shared parent are not connected by it.
func Expand(g *graph.Graph, res Result, ev graph.Evidence) Result {
	found := make(map[string]Resource, len(res.Resources))
	for _, r := range res.Resources {
		found[r.ID] = r
	}
	out := res
	out.Resources = make([]Resource, 0, len(res.Resources)+8)
	seen := map[string]bool{}
	add := func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		r, ok := found[id]
		if !ok {
			r = Resource{ID: id, Joined: true}
		}
		out.Resources = append(out.Resources, r)
	}
	seeds := res.Resources[:min(len(res.Resources), maxSeeds)]
	for i, s := range seeds {
		add(s.ID)
		var best Connection
		for _, prev := range seeds[:i] {
			c, ok := connect(g, prev.ID, s.ID, ev)
			if !ok {
				continue
			}
			if _, joinable := c.Paths[0].Join(); joinable && (best.Paths == nil || c.Paths[0].Cost < best.Paths[0].Cost) {
				best = c
			}
		}
		for _, p := range best.Paths {
			if _, joinable := p.Join(); joinable {
				for _, id := range p.Resources() {
					add(id)
				}
			}
		}
		if i < lookupSeeds {
			for _, e := range g.Edges(s.ID) {
				if e.ToOne && e.To != s.ID {
					add(e.To)
				}
			}
		}
	}
	for _, r := range res.Resources {
		add(r.ID)
	}
	// Whatever room is left goes to the next lookup level: a payment names
	// its customer only through its invoice.
	for _, s := range seeds[:min(len(seeds), lookupSeeds)] {
		for _, e := range g.Edges(s.ID) {
			if !e.ToOne {
				continue
			}
			for _, e2 := range g.Edges(e.To) {
				if e2.ToOne {
					add(e2.To)
				}
			}
		}
	}
	return out
}

// Connections reports how the resources the question names are joined,
// among those shown. It is empty when the question names fewer than two.
func Connections(g *graph.Graph, res Result, ev graph.Evidence, shown func(id string) bool) []Connection {
	var anchors []string
	for _, r := range res.Resources {
		if r.Exact && len(anchors) < maxAnchors && shown(r.ID) {
			anchors = append(anchors, r.ID)
		}
	}
	var out []Connection
	for i, a := range anchors {
		for _, b := range anchors[i+1:] {
			c, ok := connect(g, a, b, ev)
			if !ok {
				continue
			}
			c.Paths = slices.DeleteFunc(c.Paths, func(p graph.Ranked) bool {
				return slices.ContainsFunc(p.Resources(), func(id string) bool { return !shown(id) })
			})
			if len(c.Paths) > 0 {
				c.Ambiguous = c.Ambiguous && len(c.Paths) > 1
				out = append(out, c)
			}
		}
	}
	return out
}
