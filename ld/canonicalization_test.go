package ld

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// canonicalNQuads is the RDFC-1.0 canonical form of a dataset in N-Quads.
func canonicalNQuads(t *testing.T, dataset string) string {
	t.Helper()
	opts := NewJsonLdOptions("")
	opts.Algorithm = AlgorithmURDNA2015
	opts.InputFormat = "application/n-quads"
	opts.Format = "application/n-quads"
	got, err := NewJsonLdProcessor().Normalize(dataset, opts)
	require.NoError(t, err)
	return got.(string)
}

// RDF Canonicalization §4.4.3 step 2 relates a quad to "each blank node that is
// a component" of it, so once to a node that it names twice. The expected forms
// are those of rdf-canonize 5.0.0.
func TestCanonicalFormOfAQuadThatNamesANodeTwice(t *testing.T) {
	for name, tc := range map[string]struct{ dataset, want string }{
		"subject and object": {
			"_:a <http://e/p> _:a .\n_:a <http://e/p> _:b .\n",
			"_:c14n1 <http://e/p> _:c14n0 .\n_:c14n1 <http://e/p> _:c14n1 .\n",
		},
		"subject and graph": {
			"_:a <http://e/p> _:b _:a .\n",
			"_:c14n0 <http://e/p> _:c14n1 _:c14n0 .\n",
		},
		"all three": {
			"_:a <http://e/p> _:a _:a .\n_:b <http://e/p> _:c .\n",
			"_:c14n0 <http://e/p> _:c14n0 _:c14n0 .\n_:c14n2 <http://e/p> _:c14n1 .\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, canonicalNQuads(t, tc.dataset))
		})
	}
}

// "A concrete serialization of a canonicalized dataset MUST label all blank
// nodes using the canonical blank node identifiers" (§3.1): every input label
// is replaced by the canonical one.
func TestCanonicalFormReplacesEveryInputLabel(t *testing.T) {
	// the forms rdf-canonize 5.0.0 gives for the labels x and y
	for name, tc := range map[string]struct{ dataset, want string }{
		"one node":   {"_:c14n5 <http://e/p> \"a\" .\n", "_:c14n0 <http://e/p> \"a\" .\n"},
		"two nodes":  {"_:c14n0 <http://e/p> _:x .\n_:x <http://e/q> \"a\" .\n", "_:c14n0 <http://e/q> \"a\" .\n_:c14n1 <http://e/p> _:c14n0 .\n"},
		"graph name": {"_:x <http://e/p> \"a\" _:c14n1 .\n_:c14n1 <http://e/p> \"b\" .\n", "_:c14n0 <http://e/p> \"a\" _:c14n1 .\n_:c14n1 <http://e/p> \"b\" .\n"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, canonicalNQuads(t, tc.dataset))
		})
	}
}
