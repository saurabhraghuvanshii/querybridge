package adapter_test

import (
	"bytes"
	"flag"
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/saurabhraghuvanshii/querybridge/"

var update = flag.Bool("update", false, "rewrite testdata/surface.txt")

// TestSurface compares everything another module can see through pkg/adapter
// with testdata/surface.txt. The exported names are aliases, so a change in
// internal/ir or internal/schema can break an adapter without touching this
// directory; the file therefore also lists the fields and methods of every
// type that can be reached.
//
// After an intended change run: go test ./pkg/adapter -update
// and check the difference against docs/compatibility.md.
func TestSurface(t *testing.T) {
	got := surface(t, module+"pkg/adapter", module+"pkg/adapter/conformance", module+"pkg/querybridge")
	const golden = "testdata/surface.txt"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	old, now := strings.Split(string(want), "\n"), strings.Split(got, "\n")
	for _, l := range old {
		if !slices.Contains(now, l) {
			t.Errorf("removed or changed (breaks adapters): %s", l)
		}
	}
	for _, l := range now {
		if !slices.Contains(old, l) {
			t.Errorf("new: %s", l)
		}
	}
	if t.Failed() {
		t.Log("the public surface changed; see the comment on TestSurface")
	} else if got != string(want) {
		t.Error("testdata/surface.txt is not in order; run with -update")
	}
}

// surface lists the exported API of the packages, one item per line.
func surface(t *testing.T, paths ...string) string {
	t.Helper()
	// The compiler's own export data, so nothing has to be parsed here.
	cmd := exec.Command("go", append([]string{"list", "-export", "-deps", "-f", "{{.ImportPath}}={{.Export}}"}, paths...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	list, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	files := map[string]string{}
	for line := range strings.Lines(string(list)) {
		if path, file, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			files[path] = file
		}
	}
	imp := importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(files[path])
	})

	s := &surfaceWriter{seen: map[string]bool{}}
	for _, path := range paths {
		pkg, err := imp.Import(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range pkg.Scope().Names() {
			o := pkg.Scope().Lookup(name)
			if !o.Exported() {
				continue
			}
			switch o := o.(type) {
			case *types.Const:
				s.line("%s.%s %s = %s", pkg.Name(), name, s.typ(o.Type()), o.Val())
			case *types.TypeName:
				s.line("%s.%s = %s", pkg.Name(), name, s.typ(types.Unalias(o.Type())))
			default:
				s.line("%s.%s %s", pkg.Name(), name, s.typ(o.Type()))
			}
		}
	}
	for len(s.queue) > 0 { // reachable types; describing one may add more
		n := s.queue[0]
		s.queue = s.queue[1:]
		s.describe(n)
	}
	slices.Sort(s.lines)
	return strings.Join(s.lines, "\n") + "\n"
}

type surfaceWriter struct {
	lines []string
	queue []*types.Named
	seen  map[string]bool
}

func (s *surfaceWriter) line(format string, args ...any) {
	s.lines = append(s.lines, fmt.Sprintf(format, args...))
}

func qualify(p *types.Package) string { return strings.TrimPrefix(p.Path(), module) }

// typ formats t and queues this module's types in it.
func (s *surfaceWriter) typ(t types.Type) string {
	s.collect(t)
	return types.TypeString(t, qualify)
}

func (s *surfaceWriter) collect(t types.Type) {
	switch t := types.Unalias(t).(type) {
	case *types.Named:
		if p := t.Obj().Pkg(); p != nil && strings.HasPrefix(p.Path(), module) && !s.seen[t.String()] {
			s.seen[t.String()] = true
			s.queue = append(s.queue, t)
		}
	case *types.Pointer:
		s.collect(t.Elem())
	case *types.Slice:
		s.collect(t.Elem())
	case *types.Array:
		s.collect(t.Elem())
	case *types.Map:
		s.collect(t.Key())
		s.collect(t.Elem())
	case *types.Signature:
		for _, tuple := range []*types.Tuple{t.Params(), t.Results()} {
			for v := range tuple.Variables() {
				s.collect(v.Type())
			}
		}
	}
}

func (s *surfaceWriter) describe(n *types.Named) {
	name := types.TypeString(n, qualify)
	switch u := n.Underlying().(type) {
	case *types.Struct:
		for i := range u.NumFields() {
			if f := u.Field(i); f.Exported() {
				s.line("%s.%s %s `%s`", name, f.Name(), s.typ(f.Type()), u.Tag(i))
			}
		}
	case *types.Interface:
		for m := range u.Methods() {
			s.line("%s.%s %s", name, m.Name(), s.typ(m.Type()))
		}
	default:
		s.line("%s is %s", name, s.typ(u))
	}
	for m := range n.Methods() {
		if m.Exported() {
			s.line("%s.%s %s", name, m.Name(), s.typ(m.Type()))
		}
	}
}
