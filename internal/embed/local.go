package embed

import (
	"context"
	"hash/fnv"
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

const (
	localDimensions = 256
	localBatch      = 256
)

// Local is a deterministic, offline embedder: it hashes words and character
// trigrams into a fixed-size vector. Texts with similar spelling get
// similar vectors, which tolerates typos and inflections. It knows nothing
// about meaning ("buyer" and "customer" are unrelated); use a real model
// for that. It exists for tests, offline development and as a baseline.
type Local struct{}

// ID implements Embedder.
func (Local) ID() string { return "local:hash-v1:" + strconv.Itoa(localDimensions) }

// External implements Embedder: nothing leaves the process.
func (Local) External() bool { return false }

// BatchSize implements Embedder.
func (Local) BatchSize() int { return localBatch }

// Embed implements Embedder.
func (Local) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		if err := ctx.Err(); err != nil {
			return nil, llm.AsError(err)
		}
		out[i] = hashVector(t)
	}
	return out, nil
}

func hashVector(text string) []float32 {
	v := make([]float64, localDimensions)
	add := func(feature string, weight float64) {
		h := fnv.New64a()
		_, _ = h.Write([]byte(feature))
		sum := h.Sum64()
		if sum>>63 == 1 { // signed hashing: collisions cancel instead of adding up
			weight = -weight
		}
		v[sum%localDimensions] += weight
	}
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for _, w := range words {
		add("w:"+w, 1)
		r := []rune("^" + w + "$")
		for i := 0; i+3 <= len(r); i++ {
			add("t:"+string(r[i:i+3]), 0.5)
		}
	}
	var norm float64
	for _, x := range v {
		norm += x * x
	}
	out := make([]float32, localDimensions)
	if norm == 0 { // no letters or digits: a fixed direction, never a zero vector
		out[0] = 1
		return out
	}
	norm = math.Sqrt(norm)
	for i, x := range v {
		out[i] = float32(x / norm)
	}
	return out
}
