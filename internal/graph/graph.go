// Package graph finds join paths between the resources of a schema.
//
// Resources are nodes. Every foreign key or declared relationship is an
// edge that can be followed in both directions; each direction knows
// whether it is to-one (at most one row on the other side) or to-many.
//
// The graph is built from an effective schema and nothing else, so hidden
// resources, columns and relationships do not exist in it: no path can pass
// through them or reveal that they are there.
//
// The shortest path is not assumed to be the right one. Paths returns every
// simple path within a hop limit; callers rank them with Path.Cost, which
// weighs length, cardinality and what the question mentions.
package graph

import (
	"cmp"
	"slices"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Search limits.
const (
	// MaxHops is the longest path searched: two arms of a query's base.
	MaxHops = 2 * ir.MaxPathHops
	// maxVisits bounds the edges one Paths call follows.
	maxVisits = 20_000
	// maxPaths bounds the paths one Paths call returns.
	maxPaths = 64
)

// Edge is one relationship followed in one direction.
type Edge struct {
	Rel  *schema.EffectiveRelationship
	Dir  ir.Direction
	From string
	To   string
	// ToOne: following the edge yields at most one row per starting row.
	ToOne bool
	// BackToOne: the same for following it backwards.
	BackToOne bool
}

// Step returns the IR step that follows the edge.
func (e Edge) Step() ir.Step { return ir.Step{Relationship: e.Rel.ID, Direction: e.Dir} }

func (e Edge) back() Edge {
	d := ir.Reverse
	if e.Dir == ir.Reverse {
		d = ir.Forward
	}
	return Edge{Rel: e.Rel, Dir: d, From: e.To, To: e.From, ToOne: e.BackToOne, BackToOne: e.ToOne}
}

// Graph is the relationship graph of one effective schema.
type Graph struct {
	out map[string][]Edge
}

// New builds the graph of eff. Relationships whose only column is the
// tenant column are left out: scoping is the gateway's job, and through the
// tenant every table would be joined to every other.
func New(eff *schema.Effective, tenantColumn *string) *Graph {
	g := &Graph{out: make(map[string][]Edge, len(eff.Resources))}
	res := make(map[string]*schema.EffectiveResource, len(eff.Resources))
	for i := range eff.Resources {
		r := &eff.Resources[i]
		res[r.ID] = r
		g.out[r.ID] = nil
	}
	index := map[string]int{} // key columns -> position in kept
	var kept []Edge
	for i := range eff.Relationships {
		rel := &eff.Relationships[i]
		from, to := res[rel.From.Resource], res[rel.To.Resource]
		if from == nil || to == nil || !has(from, rel.From.Columns) || !has(to, rel.To.Columns) {
			continue // Merge already drops these; never rely on it alone
		}
		if tenantColumn != nil && len(rel.From.Columns) == 1 && rel.From.Columns[0] == *tenantColumn {
			continue
		}
		// The compiler accepts a to-one join only when uniqueness is
		// guaranteed; the same rule here keeps suggested paths compilable.
		e := Edge{Rel: rel, Dir: ir.Forward, From: from.ID, To: to.ID,
			ToOne:     rel.Source == schema.SourceForeignKey || to.HasUniqueKey(rel.To.Columns),
			BackToOne: rel.Cardinality == schema.OneToOne && from.HasUniqueKey(rel.From.Columns)}
		// The same columns linked twice are one connection, not a choice.
		// The better guarantee (a real foreign key) wins.
		key := strings.Join(slices.Concat([]string{from.ID}, rel.From.Columns, []string{to.ID}, rel.To.Columns), "\x00")
		if j, dup := index[key]; !dup {
			index[key] = len(kept)
			kept = append(kept, e)
		} else if kept[j].Rel.Source != schema.SourceForeignKey && rel.Source == schema.SourceForeignKey {
			kept[j] = e
		}
	}
	for _, e := range kept {
		g.out[e.From] = append(g.out[e.From], e)
		g.out[e.To] = append(g.out[e.To], e.back())
	}
	return g
}

func has(r *schema.EffectiveResource, cols []string) bool {
	for _, c := range cols {
		if !slices.ContainsFunc(r.Columns, func(ec schema.EffectiveColumn) bool { return ec.Name == c }) {
			return false
		}
	}
	return len(cols) > 0
}

// Edges returns the edges leaving resource, in a deterministic order.
func (g *Graph) Edges(resource string) []Edge { return g.out[resource] }

// Siblings returns the other relationships between the same two resources
// in the same direction as step from resource ("employee_id" and
// "approved_by" both leading to employees), and the edge step follows. ok is
// false when step does not leave resource.
func (g *Graph) Siblings(resource string, step ir.Step) (edge Edge, others []Edge, ok bool) {
	for _, e := range g.out[resource] {
		if e.Step() == step {
			edge, ok = e, true
		}
	}
	if !ok {
		return Edge{}, nil, false
	}
	for _, e := range g.out[resource] {
		if e.To == edge.To && e.Dir == edge.Dir && e.Rel.ID != edge.Rel.ID {
			others = append(others, e)
		}
	}
	return edge, others, true
}

// Path is a simple path of at least one edge: no resource occurs twice.
type Path []Edge

// Resources returns the resources on the path, both ends included.
func (p Path) Resources() []string {
	out := []string{p[0].From}
	for _, e := range p {
		out = append(out, e.To)
	}
	return out
}

// Steps returns the path as IR steps from its first resource.
func (p Path) Steps() []ir.Step {
	out := make([]ir.Step, len(p))
	for i, e := range p {
		out[i] = e.Step()
	}
	return out
}

// Join is a path split at a base resource from which both ends are reached
// by to-one steps only. A query on Base joins them without repeating rows,
// so sums and counts over Base are correct.
type Join struct {
	Base string
	// ToStart and ToEnd lead from Base to the path's two ends; either may
	// be empty.
	ToStart, ToEnd []ir.Step
}

// Join returns the split with the shortest longer arm. ok is false when
// there is none, which means joining the ends pairs unrelated rows of one
// shared parent (refunds and shipments of the same order) and inflates
// every aggregate, or when an arm is longer than the IR allows.
func (p Path) Join() (Join, bool) {
	best, bestArm := -1, ir.MaxPathHops+1
	for b := 0; b <= len(p); b++ {
		safe := true
		for i, e := range p {
			if i < b && !e.BackToOne || i >= b && !e.ToOne {
				safe = false
				break
			}
		}
		if arm := max(b, len(p)-b); safe && arm < bestArm {
			best, bestArm = b, arm
		}
	}
	if best < 0 {
		return Join{}, false
	}
	j := Join{Base: p.Resources()[best], ToStart: []ir.Step{}, ToEnd: []ir.Step{}}
	for i := best - 1; i >= 0; i-- {
		j.ToStart = append(j.ToStart, p[i].back().Step())
	}
	for _, e := range p[best:] {
		j.ToEnd = append(j.ToEnd, e.Step())
	}
	return j, true
}

// Ranking weights, in units of one hop.
const (
	mentionedEdge     = 0.5 // discount when the question names the relationship
	mentionedResource = 0.5 // discount when it names a resource on the way
	fanoutPenalty     = 3.0 // for a path without a Join
)

// Evidence says how well the question matches parts of a path, from 0 to 1.
// Either function may be nil.
type Evidence struct {
	Edge     func(Edge) float64
	Resource func(id string) float64
}

func (ev Evidence) edge(e Edge) float64 {
	if ev.Edge == nil {
		return 0
	}
	return ev.Edge(e)
}

// Cost ranks a path; lower is better. Each hop costs 1, less when the
// question names the relationship or the resource passed through, and a
// path that would inflate aggregates costs as much as three more hops.
func (p Path) Cost(ev Evidence) float64 {
	var c float64
	for i, e := range p {
		c += 1 - mentionedEdge*ev.edge(e)
		if i > 0 && ev.Resource != nil {
			c -= mentionedResource * ev.Resource(e.From)
		}
	}
	if _, ok := p.Join(); !ok {
		c += fanoutPenalty
	}
	return c
}

// Ranked is a path and its cost.
type Ranked struct {
	Path
	Cost float64
}

// Paths returns the simple paths from one resource to another with at most
// maxHops edges, cheapest first. It returns nothing when they are not
// connected. The search is breadth-first and only follows edges that can
// still reach the target within the limit; it stops at fixed bounds, after
// the shorter paths, so a dense schema cannot exhaust the gateway.
func (g *Graph) Paths(from, to string, maxHops int, ev Evidence) []Ranked {
	if from == to || maxHops <= 0 {
		return nil
	}
	maxHops = min(maxHops, MaxHops)
	dist := g.distances(to, maxHops)
	if _, ok := dist[from]; !ok {
		return nil
	}
	type node struct {
		edge   Edge
		parent int
		depth  int
	}
	queue := []node{{edge: Edge{To: from}, parent: -1}}
	var out []Ranked
	visits := 0
	for i := 0; i < len(queue) && len(out) < maxPaths && visits < maxVisits; i++ {
		n := queue[i]
		for _, e := range g.out[n.edge.To] {
			visits++
			d, reachable := dist[e.To]
			if !reachable || n.depth+1+d > maxHops {
				continue
			}
			loop := false
			for j := i; j >= 0 && !loop; j = queue[j].parent {
				loop = queue[j].edge.To == e.To
			}
			if loop {
				continue
			}
			if e.To != to {
				queue = append(queue, node{e, i, n.depth + 1})
				continue
			}
			p := Path{e}
			for j := i; queue[j].parent >= 0; j = queue[j].parent {
				p = append(p, queue[j].edge)
			}
			slices.Reverse(p)
			out = append(out, Ranked{p, p.Cost(ev)})
			if len(out) == maxPaths {
				break
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Ranked) int { return cmp.Compare(a.Cost, b.Cost) })
	return out
}

// distances returns the hop count from every resource within limit of id.
func (g *Graph) distances(id string, limit int) map[string]int {
	if _, ok := g.out[id]; !ok {
		return nil
	}
	dist := map[string]int{id: 0}
	queue := []string{id}
	for i := 0; i < len(queue); i++ {
		d := dist[queue[i]]
		if d == limit {
			break
		}
		for _, e := range g.out[queue[i]] {
			if _, seen := dist[e.To]; !seen {
				dist[e.To] = d + 1
				queue = append(queue, e.To)
			}
		}
	}
	return dist
}
