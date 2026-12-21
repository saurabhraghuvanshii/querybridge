package builtin_test

import (
	"reflect"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/examples/adapters/filterurl"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/efl"
	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
)

func TestExtraAdapters(t *testing.T) {
	// The public contract is the internal one.
	var extra adapter.Adapter = filterurl.Adapter{}
	reg, err := builtin.New(nil, nil, extra)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := reg.Kinds(), []string{"efl", "filterurl", "mongodb", "postgresql"}; !reflect.DeepEqual(got, want) {
		t.Errorf("kinds %v, want %v", got, want)
	}
	for name, extra := range map[string][]adapter.Adapter{
		"replaces a built-in kind": {efl.Adapter{}},
		"registered twice":         {filterurl.Adapter{}, filterurl.Adapter{}},
		"nil":                      {nil},
		"invalid manifest":         {oldContract{}},
	} {
		if reg, err := builtin.New(nil, nil, extra...); err == nil || reg != nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// oldContract was built for another version of the contract.
type oldContract struct{ filterurl.Adapter }

func (oldContract) Manifest() adapter.Manifest {
	m := filterurl.Adapter{}.Manifest()
	m.Interface = "qb.adapter/v0"
	return m
}
