package ir

import (
	"bytes"
	"os"
	"testing"
)

// FuzzCheck feeds arbitrary bytes to the parser and validator. Properties:
// no panics; issues are bounded; any accepted document has a canonical form
// that is itself accepted and is a fixed point of Check+Marshal.
func FuzzCheck(f *testing.F) {
	for _, file := range validFiles(f) {
		raw, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(raw)
	}
	for _, c := range invalidCases(f) {
		f.Add([]byte(c.IR))
	}
	f.Add([]byte(`{"version":"qb.ir/v1","resource":"shop.orders","resource":"x","limit":1}`))
	f.Add([]byte("{\"version\":\"qb.ir/v1\",\"resource\":\"shop.\xff\"}"))
	cat := shopCatalog(f)
	f.Fuzz(func(t *testing.T, raw []byte) {
		q, res := Check(raw, cat)
		if len(res.Issues) > MaxIssues {
			t.Fatalf("%d issues", len(res.Issues))
		}
		if !res.Valid {
			return
		}
		c1, err := Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		q2, res2 := Check(c1, cat)
		if !res2.Valid {
			t.Fatalf("canonical form rejected: %+v\n%s", res2.Issues, c1)
		}
		c2, _ := Marshal(q2)
		if !bytes.Equal(c1, c2) {
			t.Fatalf("canonical form unstable:\n%s\n%s", c1, c2)
		}
	})
}
