package ir

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

// irSchema loads the published qb.ir/v1 JSON schema from the OpenAPI
// document, so the Go validator and the contract handed to SDKs and models
// cannot drift apart silently.
func irSchema(t *testing.T) *openapi3.Schema {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("openapi.yaml invalid: %v", err)
	}
	ref := doc.Components.Schemas["IRv1Query"]
	if ref == nil || ref.Value == nil {
		t.Fatal("IRv1Query schema missing from api/openapi.yaml")
	}
	return ref.Value
}

func decodeAny(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSpecAcceptsValidCorpus(t *testing.T) {
	s := irSchema(t)
	files := validFiles(t)
	canon, _ := filepath.Glob("testdata/canonical/*.json")
	for _, file := range append(files, canon...) {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.VisitJSON(decodeAny(t, raw)); err != nil {
			t.Errorf("%s rejected by IRv1Query: %v", file, err)
		}
	}
}

// TestSpecAgreesWithValidator checks every invalid case: cases marked
// "reject" are structural and the published schema must reject them too;
// "accept" cases are only detectable with the registry (unknown names,
// types, capabilities) or with limits JSON Schema cannot express, and the
// schema must accept them, documenting exactly where the boundary lies.
func TestSpecAgreesWithValidator(t *testing.T) {
	s := irSchema(t)
	for _, c := range invalidCases(t) {
		err := s.VisitJSON(decodeAny(t, c.IR))
		switch c.Spec {
		case "reject":
			if err == nil {
				t.Errorf("%s: schema accepted a structurally invalid document", c.Name)
			}
		case "accept":
			if err != nil {
				t.Errorf("%s: schema rejected a structurally valid document: %v", c.Name, err)
			}
		default:
			t.Errorf("%s: spec must be reject or accept", c.Name)
		}
	}
}
