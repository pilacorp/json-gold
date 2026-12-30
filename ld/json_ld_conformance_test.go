package ld

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	rdfNS = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	xsdNS = "http://www.w3.org/2001/XMLSchema#"
)

// §5.1.2 step 13.8.3 puts the key of a @type map before the types of an item,
// a value object included. An array of types is no datatype (§8.2.2), so the
// value has no RDF form.
func TestValueUnderATypeContainer(t *testing.T) {
	const context = `{"@version":1.1,"K":"http://e/K","p":{"@id":"http://e/p","@container":"@type"}}`
	proc := NewJsonLdProcessor()
	for name, tc := range map[string]struct{ value, types, compacted string }{
		"string":        {`{"@value":"a"}`, `["http://e/K"]`, `{"@type":"K","@value":"a"}`},
		"number":        {`{"@value":1}`, `["http://e/K"]`, `{"@type":"K","@value":1}`},
		"typed":         {`{"@value":"a","@type":"http://e/T"}`, `["http://e/K","http://e/T"]`, `{"@type":["K","http://e/T"],"@value":"a"}`},
		"JSON literal":  {`{"@value":[],"@type":"@json"}`, `["http://e/K","@json"]`, `{"@type":["K","@json"],"@value":[]}`},
		"with language": {`{"@value":"a","@language":"en"}`, `["http://e/K"]`, `{"@type":"K","@value":"a","@language":"en"}`},
	} {
		t.Run(name, func(t *testing.T) {
			doc := fromJSON(t, `{"@context":`+context+`,"@id":"http://e/s","http://e/q":"kept","p":{"K":`+tc.value+`}}`)

			expanded, err := proc.Expand(doc, nil)
			require.NoError(t, err)
			value := expanded[0].(map[string]interface{})["http://e/p"].([]interface{})[0].(map[string]interface{})
			assert.JSONEq(t, tc.types, toJSON(t, value["@type"]))

			flattened, err := proc.Flatten(doc, nil, nil)
			require.NoError(t, err)
			assert.JSONEq(t, toJSON(t, expanded), toJSON(t, flattened))

			compacted, err := proc.Compact(doc, fromJSON(t, context), nil)
			require.NoError(t, err)
			assert.JSONEq(t, tc.compacted, toJSON(t, compacted["http://e/p"]))

			opts := NewJsonLdOptions("")
			opts.Format = "application/n-quads"
			quads, err := proc.Normalize(doc, opts)
			require.NoError(t, err)
			assert.Equal(t, "<http://e/s> <http://e/q> \"kept\" .\n", quads)

			// Object to RDF Conversion (§8.2.2) leaves out the p value: its
			// datatype is the array of types, neither a well-formed IRI nor
			// @json, so the term is null and the statement is dropped. Only the
			// kept triple remains.
			rdf, err := proc.ToRDF(doc, opts)
			require.NoError(t, err)
			assert.Equal(t, "<http://e/s> <http://e/q> \"kept\" .\n", rdf)

			opts.SafeMode = true
			_, err = proc.Normalize(doc, opts)
			var ldErr *JsonLdError
			require.True(t, errors.As(err, &ldErr), "%v", err)
			assert.Equal(t, InvalidRdfTerm, ldErr.Code)

			_, err = proc.ToRDF(doc, opts)
			require.True(t, errors.As(err, &ldErr), "%v", err)
			assert.Equal(t, InvalidRdfTerm, ldErr.Code)
		})
	}
}

// §8.4.2: a list node is a blank node with one rdf:first and one rdf:rest.
// Any other node keeps its statements.
func TestFromRDFListNodes(t *testing.T) {
	const s, first, rest, end = "<http://e/s> <http://e/p> ", " <" + rdfNS + "first> ", " <" + rdfNS + "rest> ", "<" + rdfNS + "nil> .\n"
	for name, tc := range map[string]struct{ quads, want string }{
		"list": {
			s + "_:a .\n_:a" + first + "\"1\" .\n_:a" + rest + end,
			`[{"@id":"http://e/s","http://e/p":[{"@list":[{"@value":"1"}]}]}]`,
		},
		"no rdf:first": {
			s + "_:a .\n_:a" + rest + end,
			`[{"@id":"_:a","` + rdfNS + `rest":[{"@list":[]}]},{"@id":"http://e/s","http://e/p":[{"@id":"_:a"}]}]`,
		},
		// A referenced-once blank node with rdf:rest, one other property and no
		// rdf:first: the guard must keep it a plain node. Weaken len(first) != 1
		// to > 1 and it reads as a well-formed list node, so reconstruction
		// indexes the absent rdf:first and panics.
		"no rdf:first with another property": {
			s + "_:a .\n_:a <http://e/q> \"x\" .\n_:a" + rest + end,
			`[{"@id":"_:a","http://e/q":[{"@value":"x"}],"` + rdfNS + `rest":[{"@list":[]}]},{"@id":"http://e/s","http://e/p":[{"@id":"_:a"}]}]`,
		},
		"no rdf:first before a list node": {
			s + "_:a .\n_:a" + rest + "_:b .\n_:b" + first + "\"2\" .\n_:b" + rest + end,
			`[{"@id":"_:a","` + rdfNS + `rest":[{"@list":[{"@value":"2"}]}]},{"@id":"http://e/s","http://e/p":[{"@id":"_:a"}]}]`,
		},
		"IRI": {
			s + "<http://e/l> .\n<http://e/l>" + first + "\"1\" .\n<http://e/l>" + rest + end,
			`[{"@id":"http://e/l","` + rdfNS + `first":[{"@value":"1"}],"` + rdfNS + `rest":[{"@list":[]}]},{"@id":"http://e/s","http://e/p":[{"@id":"http://e/l"}]}]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := NewJsonLdProcessor().FromRDF(tc.quads, nil)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, toJSON(t, got))
		})
	}
}

// §8.4.2 leaves out a value only if an equivalent one is there already.
func TestFromRDFKeepsDifferentValues(t *testing.T) {
	literal := func(value, datatype string) string {
		return "<http://e/s> <http://e/p> \"" + value + "\"^^<" + datatype + "> .\n"
	}
	for name, tc := range map[string]struct{ quads, want string }{
		"close doubles": {
			literal("1.0E-9", xsdNS+"double") + literal("2.0E-9", xsdNS+"double"),
			`[{"@value":1e-9},{"@value":2e-9}]`,
		},
		"a number and its text": {
			literal("1.5", xsdNS+"double") + literal("1.500000", xsdNS+"string"),
			`[{"@value":1.5},{"@value":"1.500000"}]`,
		},
		"large integers": {
			literal("9007199254740992", xsdNS+"integer") + literal("9007199254740993", xsdNS+"integer"),
			`[{"@value":9007199254740992},{"@value":9007199254740993}]`,
		},
		"one number": {
			literal("1.0E0", xsdNS+"double") + literal("1", xsdNS+"integer") + literal("01", xsdNS+"integer"),
			`[{"@value":1}]`,
		},
		"JSON literals": {
			literal("[1,2]", RDFJSONLiteral) + literal("[2,1]", RDFJSONLiteral) + literal("[1, 2]", RDFJSONLiteral),
			`[{"@type":"@json","@value":[1,2]},{"@type":"@json","@value":[2,1]}]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dataset, err := ParseNQuads(tc.quads)
			require.NoError(t, err)
			// the quads built by hand, as a caller of the API can
			plain := NewRDFDataset()
			plain.Graphs["@default"] = dataset.Graphs["@default"]
			opts := NewJsonLdOptions("")
			opts.UseNativeTypes = true
			for _, input := range []*RDFDataset{dataset, plain} {
				got, err := NewJsonLdApi().FromRDF(input, opts)
				require.NoError(t, err)
				// compared as text: a float64 cannot tell the large integers apart
				assert.Equal(t, `[{"@id":"http://e/s","http://e/p":`+tc.want+`}]`, toJSON(t, got))
			}
		})
	}
}

// §5.1.2 step 13.7 adds the direction of the term to each value.
func TestLanguageMapWithADirection(t *testing.T) {
	const context = `{"@version":1.1,"p":{"@id":"http://e/p","@container":"@language","@direction":"rtl"}}`
	proc := NewJsonLdProcessor()
	doc := fromJSON(t, `{"@context":`+context+`,"@id":"http://e/s","p":{"en":"a"}}`)
	compacted, err := proc.Compact(doc, fromJSON(t, context), nil)
	require.NoError(t, err)
	assert.JSONEq(t, toJSON(t, doc), toJSON(t, compacted))
}

// Values that name an IRI in one short form share the IRI built for it.
func TestValuesShareABuiltIRI(t *testing.T) {
	for name, tc := range map[string]struct{ context, id string }{
		"compact IRI":      {`{"q":"http://e/ns#"}`, "q:x"},
		"@vocab":           {`{"@vocab":"http://e/ns#"}`, "x"},
		"relative to base": {`{"@base":"http://e/"}`, "x"},
	} {
		t.Run(name, func(t *testing.T) {
			key := "@type"
			if name == "relative to base" {
				key = "@id"
			}
			item := `{"` + key + `":"` + tc.id + `","http://e/v":1}`
			expanded, err := NewJsonLdProcessor().Expand(fromJSON(t,
				`{"@context":`+tc.context+`,"@id":"http://e/s","http://e/p":[`+item+`,`+item+`]}`), nil)
			require.NoError(t, err)
			ids := make(map[stringID]bool)
			for _, value := range expanded[0].(map[string]interface{})["http://e/p"].([]interface{}) {
				ids[identify(Arrayify(value.(map[string]interface{})[key])[0].(string))] = true
			}
			assert.Len(t, ids, 1)
		})
	}
}

// §6.2.2 step 5: every term with a true prefix flag can make a compact IRI,
// and the shortest, then the least, is taken.
func TestCompactIRIByPrefix(t *testing.T) {
	ctx, err := NewContext(nil, nil).Parse(fromJSON(t, `{"@version":1.1,
		"a":{"@id":"http://e/a/"},
		"ab":{"@id":"http://e/a/","@prefix":true},
		"ac":{"@id":"http://e/a/","@prefix":true},
		"long":{"@id":"http://e/a/b/","@prefix":true},
		"ab:taken":null,
		"m":{"@id":"http://e/m/","@prefix":true}}`))
	require.NoError(t, err)
	for iri, want := range map[string]string{
		"http://e/a/x":     "ab:x",
		"http://e/a/b/x":   "ab:b/x", // as long as long:x, and less
		"http://e/a/taken": "ac:taken",
		"http://e/a/b/":    "ab:b/",
		"http://e/m/":      "http://e/m/",
		"http://e/m/x":     "m:x",
		"http://e/z":       "http://e/z",
		"http://e/":        "http://e/",
	} {
		got, err := ctx.CompactIri(iri, nil, false, false)
		require.NoError(t, err)
		assert.Equal(t, want, got, iri)
	}
}

// §4.3.2 takes the terms shortest first, then in lexicographical order, and
// keeps the first one for a type.
func TestShortestTermForAType(t *testing.T) {
	for name, tc := range map[string]struct{ mapping, value, want string }{
		"datatype": {`"@type":"http://e/T"`, `{"@value":"x","@type":"http://e/T"}`, `"x"`},
		"@id":      {`"@type":"@id"`, `{"@id":"http://e/o"}`, `"http://e/o"`},
		"@json":    {`"@type":"@json"`, `{"@value":{"a":1},"@type":"@json"}`, `{"a":1}`},
	} {
		t.Run(name, func(t *testing.T) {
			definition := `{"@id":"http://e/p",` + tc.mapping + `}`
			context := fromJSON(t, `{"@version":1.1,"b":`+definition+`,"a":`+definition+`,"aa":`+definition+`}`)
			got, err := NewJsonLdProcessor().Compact(fromJSON(t, `{"http://e/p":`+tc.value+`}`), context, nil)
			require.NoError(t, err)
			delete(got, "@context")
			assert.JSONEq(t, `{"a":`+tc.want+`}`, toJSON(t, got))
		})
	}
}

// A caller may change the output of Expand and Flatten and still use the input.
func TestExpandedJSONLiteralIsACopy(t *testing.T) {
	proc := NewJsonLdProcessor()
	for name, doc := range map[string]string{
		"term":         `{"@context":{"@version":1.1,"j":{"@id":"http://e/j","@type":"@json"}},"@id":"http://e/s","j":{"a":["b"]}}`,
		"value object": `{"@id":"http://e/s","http://e/j":{"@type":"@json","@value":{"a":["b"]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			in := fromJSON(t, doc)
			expanded, err := proc.Expand(in, nil)
			require.NoError(t, err)
			flattened, err := proc.Flatten(in, nil, nil)
			require.NoError(t, err)
			for _, out := range [][]interface{}{expanded, flattened.([]interface{})} {
				value := out[0].(map[string]interface{})["http://e/j"].([]interface{})[0].(map[string]interface{})["@value"]
				value.(map[string]interface{})["a"].([]interface{})[0] = "changed"
			}
			assert.JSONEq(t, doc, toJSON(t, in))
		})
	}
}

// §5.1.2 step 13.8.3: an entry whose key expands to @none gets no index, id
// or type, so compaction must not use such a value as the key. An empty
// string is a key like any other.
func TestMapKeysThatReadAsNone(t *testing.T) {
	const context = `{"@version":1.1,"none":"@none","i":"http://e/i","q":"http://e/q",
		"p":{"@id":"http://e/p","@container":"@index","@index":"i"},
		"byID":{"@id":"http://e/byID","@container":"@id"},
		"byIndex":{"@id":"http://e/byIndex","@container":"@index"}}`
	proc := NewJsonLdProcessor()
	// compactedOut, when set, is what the compact direction produces: a key that
	// reads as @none drops the value equal to it (§6.1.2: the map key is the
	// first value of the container key and that entry is removed; no exception
	// for an alias of @none). The round trip is then lossy — the standard's own.
	for name, tc := range map[string]struct{ compacted, property, expanded, compactedOut string }{
		"no index property":     {compacted: `"p":{"none":{"q":"v"}}`, property: "p", expanded: `{"http://e/q":[{"@value":"v"}]}`},
		"alias as a value":      {compacted: `"p":{"none":{"i":"none","q":"v"}}`, property: "p", expanded: `{"http://e/i":[{"@value":"none"}],"http://e/q":[{"@value":"v"}]}`, compactedOut: `"p":{"none":{"q":"v"}}`},
		"@none as a value":      {compacted: `"p":{"none":{"i":["@none","z"],"q":"v"}}`, property: "p", expanded: `{"http://e/i":[{"@value":"@none"},{"@value":"z"}],"http://e/q":[{"@value":"v"}]}`, compactedOut: `"p":{"@none":{"i":"z","q":"v"}}`},
		"empty index property":  {compacted: `"p":{"":{"q":"v"}}`, property: "p", expanded: `{"http://e/i":[{"@value":""}],"http://e/q":[{"@value":"v"}]}`},
		"empty @index":          {compacted: `"byIndex":{"":{"q":"v"}}`, property: "byIndex", expanded: `{"@index":"","http://e/q":[{"@value":"v"}]}`},
		"@id the alias expands": {compacted: `"byID":{"none":{"@id":"none","q":"v"}}`, property: "byID", expanded: `{"@id":"http://e/none","http://e/q":[{"@value":"v"}]}`, compactedOut: `"byID":{"none":{"q":"v"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			opts := NewJsonLdOptions("http://e/")
			compacted := `{"@context":` + context + `,` + tc.compacted + `}`
			expanded := `[{"http://e/` + tc.property + `":[` + tc.expanded + `]}]`

			got, err := proc.Expand(fromJSON(t, compacted), opts)
			require.NoError(t, err)
			assert.JSONEq(t, expanded, toJSON(t, got))

			wantBack := tc.compacted
			if tc.compactedOut != "" {
				wantBack = tc.compactedOut
			}
			back, err := proc.Compact(fromJSON(t, expanded), fromJSON(t, context), opts)
			require.NoError(t, err)
			assert.JSONEq(t, `{"@context":`+context+`,`+wantBack+`}`, toJSON(t, back))
		})
	}
}

// Framing §4.1.3 step 4.7.3: where a frame has no first value, a frame with
// only the flags is used.
func TestFrameWithoutAFirstValue(t *testing.T) {
	const context = `{"p":"http://e/p"}`
	const doc = `{"@context":` + context + `,"@id":"http://e/s","p":[{"@id":"http://e/o","p":"v"},{"@list":[{"@id":"http://e/l","p":"w"}]}]}`
	const none = `{"@context":` + context + `,"@graph":[]}`
	for name, tc := range map[string]struct{ frame, want string }{
		"empty array":         {`{"@context":` + context + `,"@id":"http://e/s","p":[]}`, doc},
		"empty list":          {`{"@context":` + context + `,"@id":"http://e/s","p":{"@list":[]}}`, doc},
		"empty list, no @id":  {`{"@context":` + context + `,"p":{"@list":[]}}`, none},
		"empty array, no @id": {`{"@context":` + context + `,"p":[]}`, none},
	} {
		t.Run(name, func(t *testing.T) {
			opts := NewJsonLdOptions("")
			opts.OmitGraph = true
			got, err := NewJsonLdProcessor().Frame(fromJSON(t, doc), fromJSON(t, tc.frame), opts)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, toJSON(t, got))
		})
	}
}

// §6.2.2 offers the @id and @type containers to node objects, not to lists.
func TestNoIDOrTypeMapForAList(t *testing.T) {
	const list = `{"http://e/p":[{"@list":[{"@id":"http://e/o"}]}]}`
	for name, tc := range map[string]struct{ context, want string }{
		"@id":               {`{"p":{"@id":"http://e/p","@container":"@id"}}`, `{"http://e/p":{"@list":[{"@id":"http://e/o"}]}}`},
		"@type":             {`{"p":{"@id":"http://e/p","@container":"@type"}}`, `{"http://e/p":{"@list":[{"@id":"http://e/o"}]}}`},
		"@id and a @list":   {`{"p":{"@id":"http://e/p","@container":"@id"},"plist":{"@id":"http://e/p","@container":"@list"}}`, `{"plist":[{"@id":"http://e/o"}]}`},
		"@id of type @json": {`{"p":{"@id":"http://e/p","@container":"@id","@type":"@json"}}`, `{"http://e/p":{"@list":[{"@id":"http://e/o"}]}}`},
	} {
		t.Run(name, func(t *testing.T) {
			context := fromJSON(t, tc.context)
			context.(map[string]interface{})["@version"] = 1.1
			got, err := NewJsonLdProcessor().Compact(fromJSON(t, list), context, nil)
			require.NoError(t, err)
			delete(got, "@context")
			assert.JSONEq(t, tc.want, toJSON(t, got))
		})
	}
}
