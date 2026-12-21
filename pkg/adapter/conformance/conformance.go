// Package conformance tests adapters written outside this repository:
//
//	func TestConformance(t *testing.T) { conformance.Run(t, Adapter{}) }
//
// It needs no database and no network. It checks that the adapter does what
// its manifest says and refuses the rest, keeps values out of the text, and
// always applies the tenant and the policy's row conditions. It cannot check
// that a query returns the right rows; test that against the real system.
package conformance

import (
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/conformance"
	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
)

// Fixture is a synthetic schema to write your own compile tests with: Parse
// validates a qb.ir/v1 document, Filter a policy's row condition, and Schema
// goes into adapter.Request.
type Fixture = conformance.Fixture

// Now is the time the suite uses for relative values.
var Now = conformance.Now

// Run runs the suite against a.
func Run(t *testing.T, a adapter.Adapter) {
	t.Helper()
	conformance.Run(t, a)
}

// Load returns the fixture "shop", a small multi-tenant store, or "lab", one
// table with a column of every type.
func Load(t testing.TB, name string) *Fixture {
	t.Helper()
	return conformance.Load(t, name)
}
