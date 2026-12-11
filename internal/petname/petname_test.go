package petname

import (
	"math/rand"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGenerate_Deterministic(t *testing.T) {
	// Using the same seed should produce the same results
	r1 := rand.New(rand.NewSource(42))
	r2 := rand.New(rand.NewSource(42))

	result1 := Generate(r1, 2, "-")
	result2 := Generate(r2, 2, "-")

	assert.Equal(t, result1, result2)
}

func TestGenerate_OneWord(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	result := Generate(r, 1, "-")

	// Should be just a name (animal)
	assert.NotEmpty(t, result)
	assert.NotContains(t, result, "-")
}

func TestGenerate_TwoWords(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	result := Generate(r, 2, "-")

	// Should be adjective-name
	assert.NotEmpty(t, result)
	assert.Contains(t, result, "-")
}

func TestGenerate_ThreeWords(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	result := Generate(r, 3, "-")

	// Should be adjective-adjective-name
	assert.NotEmpty(t, result)
	// Count dashes
	dashes := 0
	for _, c := range result {
		if c == '-' {
			dashes++
		}
	}
	assert.Equal(t, 2, dashes)
}

func TestAdjective(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	result := Adjective(r)
	assert.NotEmpty(t, result)
}

func TestName(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	result := Name(r)
	assert.NotEmpty(t, result)
}

func TestGenerate_ZeroWords(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	result := Generate(r, 0, "-")

	// Should be treated as 1 word (just a name)
	assert.NotEmpty(t, result)
	assert.NotContains(t, result, "-")
}

func TestGenerate_NegativeWords(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	result := Generate(r, -5, "-")

	// Should be treated as 1 word (just a name)
	assert.NotEmpty(t, result)
	assert.NotContains(t, result, "-")
}
