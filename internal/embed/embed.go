// Package embed turns short texts (schema metadata and end-user questions)
// into vectors for similarity search.
//
// Embedders classify failures with llm.Error so callers share one retry
// and degradation policy. Vectors are untrusted numbers: Check rejects
// wrong counts, wrong dimensions, non-finite and all-zero vectors before
// anything is stored or compared.
package embed

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

// Embedder computes embeddings with one model.
type Embedder interface {
	// ID identifies provider, model and dimensions ("local:hash-v1:256").
	// Vectors with different IDs are never compared: changing the model
	// makes every stored embedding unusable until the index is refreshed.
	ID() string
	// External reports whether texts leave the gateway's host.
	External() bool
	// BatchSize is the most texts one Embed call accepts.
	BatchSize() int
	// Embed returns one vector per text, in order. It must honour ctx and
	// return *llm.Error for every failure.
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// MaxDimensions is the largest supported vector size.
const MaxDimensions = 4096

// Check verifies that vecs holds exactly n usable vectors of size dims.
func Check(vecs [][]float32, n, dims int) error {
	if len(vecs) != n {
		return invalid("expected %d vectors, got %d", n, len(vecs))
	}
	for i, v := range vecs {
		if len(v) != dims {
			return invalid("vector %d has %d dimensions, expected %d", i, len(v), dims)
		}
		var norm float64
		for _, x := range v {
			norm += float64(x) * float64(x)
		}
		if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
			return invalid("vector %d is zero or not finite", i)
		}
	}
	return nil
}

// invalid reports unusable output. It is not retryable: the configured
// model or dimensions are wrong.
func invalid(format string, args ...any) error {
	return &llm.Error{Kind: llm.KindMisconfigured, Err: errors.New("embeddings: " + fmt.Sprintf(format, args...))}
}
