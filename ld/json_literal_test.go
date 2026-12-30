package ld

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// jsonLiterals are JSON values whose entries, arrays and nulls mean something
// to JSON-LD when they stand outside a literal.
var jsonLiterals = []string{
	`{"@type":"x"}`,
	`{"@type":"x","type":"y"}`,
	`{"@id":"x","id":"y"}`,
	`{"http://e/j":1,"j":2}`,
	`{"@index":"i","a":1}`,
	`{"@value":"v","@language":"EN"}`,
	`{"@type":"@json","@value":null}`,
	`{"@list":[1]}`,
	`{"@set":[1]}`,
	`{"@graph":[{"@id":"_:b9"}]}`,
	`{"@context":{"a":"http://e/a"},"a":1}`,
	`{"@preserve":[1]}`,
	`{"@none":["x"]}`,
	`{"a":["b"],"e":[],"n":[null]}`,
	`{}`,
	`[]`,
	`["a"]`,
	`[["a"]]`,
	`[[]]`,
	`[null]`,
	`[null,1]`,
	`["b","a","b"]`,
	`[{"a":1}]`,
	`[{"@type":"x","type":"y"}]`,
	`null`,
	`"_:b0"`,
	`1.5`,
	`true`,
}

const literalNode = `{"@context":%s,"id":"http://e/s","http://e/j":%s}`

func fromJSON(t *testing.T, doc string) interface{} {
	t.Helper()
	var v interface{}
	require.NoError(t, json.Unmarshal([]byte(doc), &v), doc)
	return v
}

func toJSON(t *testing.T, v interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// JSON-LD 1.1 §4.2.2: the value of a JSON literal is kept as written by
// compaction and framing, and the compacted document expands to the same
// literal. Each runs many times because the entries of a map have no order.
func TestJSONLiteralIsKeptAsWritten(t *testing.T) {
	const typed = `{"@version":1.1,"id":"@id","type":"@type","j":{"@id":"http://e/j","@type":"@json"}}`
	const untyped = `{"@version":1.1,"id":"@id","type":"@type","value":"@value","j":"http://e/j"}`
	proc := NewJsonLdProcessor()
	opts := NewJsonLdOptions("")
	opts.OmitGraph = true

	for _, literal := range jsonLiterals {
		value := fmt.Sprintf(`{"@type":"@json","@value":%s}`, literal)
		for name, tc := range map[string]struct{ context, want string }{
			"typed term":   {typed, literal},
			"untyped term": {untyped, fmt.Sprintf(`{"type":"@json","value":%s}`, literal)},
		} {
			t.Run(name+"/"+literal, func(t *testing.T) {
				in := fromJSON(t, fmt.Sprintf(literalNode, tc.context, value))
				context := in.(map[string]interface{})["@context"]
				expanded, err := proc.Expand(in, nil)
				require.NoError(t, err)
				assert.JSONEq(t, fmt.Sprintf(`[{"@id":"http://e/s","http://e/j":[%s]}]`, value), toJSON(t, expanded))

				want := fmt.Sprintf(`{"@context":%s,"id":"http://e/s","j":%s}`, tc.context, tc.want)
				inGraph := fmt.Sprintf(`{"@context":%s,"@graph":[{"id":"http://e/s","j":%s}]}`, tc.context, tc.want)
				for range 100 {
					compacted, err := proc.Compact(in, context, nil)
					require.NoError(t, err)
					require.JSONEq(t, want, toJSON(t, compacted))

					framed, err := proc.Frame(in, map[string]interface{}{"@context": context}, opts)
					require.NoError(t, err)
					require.JSONEq(t, want, toJSON(t, framed))

					flattened, err := proc.Flatten(in, context, nil)
					require.NoError(t, err)
					require.JSONEq(t, inGraph, toJSON(t, flattened))
				}
				again, err := proc.Expand(fromJSON(t, want), nil)
				require.NoError(t, err)
				assert.Equal(t, toJSON(t, expanded), toJSON(t, again))
			})
		}
	}
}

// Literals go through toRDF and fromRDF unchanged, and two that differ stay
// two values: the order of an array is part of the literal.
func TestJSONLiteralsSurviveRDF(t *testing.T) {
	literals := append([]string{
		`["a","b"]`, `["b","a"]`, `["a","b","c"]`, `{"a":["x","y"]}`, `{"a":["y","x"]}`, `1.0000001`, `1.0000002`,
		`"true"`, `"1.5"`, `{"a":{"b":1}}`, `{"a":{"b":2}}`, `{"a":{"c":1}}`, `{"a":{"b":1,"c":1}}`,
	}, jsonLiterals...)
	want := make([]string, 0, len(literals))
	for _, literal := range literals {
		want = append(want, toJSON(t, fromJSON(t, fmt.Sprintf(`{"@type":"@json","@value":%s}`, literal))))
	}
	in := fromJSON(t, fmt.Sprintf(`{"@id":"http://e/s","http://e/j":[%s]}`, strings.Join(want, ",")))
	rdf, err := NewJsonLdProcessor().ToRDF(in, nil)
	require.NoError(t, err)

	// a dataset a caller builds may hold a quad twice
	dataset := rdf.(*RDFDataset)
	quads := dataset.Graphs["@default"]
	require.Len(t, quads, len(literals))
	dataset.Graphs["@default"] = append(quads, quads...)
	back, err := NewJsonLdApi().FromRDF(dataset, NewJsonLdOptions(""))
	require.NoError(t, err)

	got := make([]string, 0, len(literals))
	for _, value := range back[0].(map[string]interface{})["http://e/j"].([]interface{}) {
		got = append(got, toJSON(t, value))
	}
	assert.ElementsMatch(t, want, got)
}

// §6.1.2 wraps a value in an array under @container @set or without
// compactArrays. An array literal is that array already (test compact #tjs07);
// a second literal is a second item, whatever each one holds.
func TestJSONLiteralInAnArray(t *testing.T) {
	const set = `{"@version":1.1,"id":"@id","j":{"@id":"http://e/j","@type":"@json","@container":"@set"}}`
	const plain = `{"@version":1.1,"id":"@id","j":{"@id":"http://e/j","@type":"@json"}}`
	const list = `{"@version":1.1,"id":"@id","j":{"@id":"http://e/j","@type":"@json","@container":"@list"}}`
	item := func(literal string) string { return fmt.Sprintf(`{"@type":"@json","@value":%s}`, literal) }

	for name, tc := range map[string]struct {
		context, values, want string
		keepArrays            bool
	}{
		"set, array":           {set, item(`["a"]`), `["a"]`, false},
		"set, empty array":     {set, item(`[]`), `[]`, false},
		"set, map":             {set, item(`{"@type":"x"}`), `[{"@type":"x"}]`, false},
		"set, null":            {set, item(`null`), `[null]`, false},
		"set, two arrays":      {set, item(`["a"]`) + "," + item(`["b"]`), `[["a"],["b"]]`, false},
		"arrays kept, array":   {plain, item(`["a"]`), `["a"]`, true},
		"arrays kept, string":  {plain, item(`"a"`), `["a"]`, true},
		"two arrays":           {plain, item(`["a"]`) + "," + item(`[["b"]]`), `[["a"],[["b"]]]`, false},
		"empty array and null": {plain, item(`[]`) + "," + item(`null`), `[[],null]`, false},
		"list":                 {list, `{"@list":[` + item(`["a"]`) + "," + item(`null`) + `]}`, `[["a"],null]`, false},
		"list of one":          {list, `{"@list":[` + item(`["a"]`) + `]}`, `[["a"]]`, false},
		"list object":          {plain, `{"@list":[` + item(`["a"]`) + `]}`, `{"@list":[["a"]]}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			opts := NewJsonLdOptions("")
			opts.CompactArrays = !tc.keepArrays
			in := fromJSON(t, fmt.Sprintf(`{"@id":"http://e/s","http://e/j":[%s]}`, tc.values))
			out, err := NewJsonLdProcessor().Compact(in, fromJSON(t, tc.context), opts)
			require.NoError(t, err)
			node := out
			if graph, wrapped := out["@graph"].([]interface{}); wrapped {
				node = graph[0].(map[string]interface{})
			}
			assert.JSONEq(t, tc.want, toJSON(t, node["j"]))
		})
	}
}

// API §5.1.2 step 13.6 takes the value of an @json term before the steps that
// read a map by the term's container.
func TestJSONLiteralUnderAContainer(t *testing.T) {
	for _, container := range []string{`"@set"`, `"@index"`, `"@language"`, `"@id"`, `["@graph","@index"]`, `["@graph","@id"]`} {
		for _, literal := range jsonLiterals {
			t.Run(container+"/"+literal, func(t *testing.T) {
				doc := fmt.Sprintf(`{"@context":{"@version":1.1,"j":{"@id":"http://e/j","@type":"@json","@container":%s}},
					"@id":"http://e/s","j":%s}`, container, literal)
				out, err := NewJsonLdProcessor().Expand(fromJSON(t, doc), nil)
				require.NoError(t, err)
				assert.JSONEq(t, fmt.Sprintf(`[{"@id":"http://e/s","http://e/j":[{"@type":"@json","@value":%s}]}]`, literal),
					toJSON(t, out))
			})
		}
	}
}

// Compaction does not put a literal in an index map of an @json term, which
// expansion reads as the literal; a term without a type has one.
func TestJSONLiteralWithAnIndex(t *testing.T) {
	const typed = `"j":{"@id":"http://e/j","@type":"@json","@container":%s}`
	const indexed = `{"http://e/j":{"@type":"@json","@value":%[1]s,"@index":"x"}}`
	const mapped = `{"k":{"x":{"@type":"@json","@value":%[1]s}}}`
	for name, tc := range map[string]struct{ context, want string }{
		"index":          {fmt.Sprintf(typed, `"@index"`), indexed},
		"index and set":  {fmt.Sprintf(typed, `["@index","@set"]`), indexed},
		"property index": {fmt.Sprintf(typed, `"@index","@index":"http://e/i"`), indexed},
		"untyped term": {fmt.Sprintf(typed, `"@index"`) + `,"k":{"@id":"http://e/j","@container":"@index"}`,
			mapped},
	} {
		for _, literal := range jsonLiterals {
			t.Run(name+"/"+literal, func(t *testing.T) {
				in := fromJSON(t, fmt.Sprintf(`[{"http://e/j":[{"@type":"@json","@value":%s,"@index":"x"}]}]`, literal))
				out, err := NewJsonLdProcessor().Compact(in, fromJSON(t, `{"@version":1.1,`+tc.context+`}`), nil)
				require.NoError(t, err)
				back, err := NewJsonLdProcessor().Expand(out, nil)
				require.NoError(t, err)
				assert.Equal(t, toJSON(t, in), toJSON(t, back))
				delete(out, "@context")
				assert.JSONEq(t, fmt.Sprintf(tc.want, literal), toJSON(t, out))
			})
		}
	}
}

// A term named by its own IRI is found by that name, whatever container it
// has. An @json term has no map in it, so the literal stands there itself.
func TestJSONLiteralUnderATermNamedByItsIRI(t *testing.T) {
	for _, container := range []string{`"@index"`, `"@index","@index":"http://e/i"`, `"@language"`, `"@id"`} {
		context := fromJSON(t, fmt.Sprintf(`{"@version":1.1,"http://e/j":{"@type":"@json","@container":%s}}`, container))
		for _, literal := range jsonLiterals {
			in := fromJSON(t, fmt.Sprintf(`[{"http://e/j":[{"@type":"@json","@value":%s}]}]`, literal))
			out, err := NewJsonLdProcessor().Compact(in, context, nil)
			require.NoError(t, err)
			back, err := NewJsonLdProcessor().Expand(out, nil)
			require.NoError(t, err)
			assert.Equal(t, toJSON(t, in), toJSON(t, back), container)
		}
	}
}

// A term with a property-valued index takes a literal without the index under
// @none or its alias, and expansion reads it back (API §5.1.2 step 13.8.3.7.2). Under any
// other key the literal would get a property.
func TestJSONLiteralUnderNone(t *testing.T) {
	const term = `"j":{"@id":"http://e/j","@container":"@index","@index":"http://e/i"}`
	for none, context := range map[string]string{
		"@none": `{"@version":1.1,` + term + `}`,
		"none":  `{"@version":1.1,"none":"@none",` + term + `}`,
	} {
		for _, literal := range jsonLiterals {
			in := fromJSON(t, fmt.Sprintf(`[{"http://e/j":[{"@type":"@json","@value":%s}]}]`, literal))
			out, err := NewJsonLdProcessor().Compact(in, fromJSON(t, context), nil)
			require.NoError(t, err)
			require.Contains(t, out["j"], none)
			back, err := NewJsonLdProcessor().Expand(out, nil)
			require.NoError(t, err)
			assert.Equal(t, toJSON(t, in), toJSON(t, back))

			out["j"] = map[string]interface{}{"x": out["j"].(map[string]interface{})[none]}
			_, err = NewJsonLdProcessor().Expand(out, nil)
			assert.ErrorContains(t, err, string(InvalidValueObject))
		}
	}
}

// The literal is the graph's content itself, so an array is not put in another.
func TestJSONLiteralArrayInAGraph(t *testing.T) {
	for _, container := range []string{`"@graph"`, `"@graph","@set"`} {
		for _, literal := range []string{`[]`, `["a"]`, `[["a"]]`, `[null]`, `["a",{"b":1}]`} {
			for _, compactArrays := range []bool{true, false} {
				in := fromJSON(t, fmt.Sprintf(`{"@context":{"@version":1.1,"http://e/j":{"@type":"@json","@container":[%s]}},
					"@id":"http://e/s","http://e/j":%s}`, container, literal))
				want, err := NewJsonLdProcessor().Expand(in, nil)
				require.NoError(t, err)
				opts := NewJsonLdOptions("")
				opts.CompactArrays = compactArrays
				out, err := NewJsonLdProcessor().Compact(in, in.(map[string]interface{})["@context"], opts)
				require.NoError(t, err)
				back, err := NewJsonLdProcessor().Expand(out, nil)
				require.NoError(t, err)
				assert.JSONEq(t, fmt.Sprintf(`[{"@id":"http://e/s","http://e/j":[{"@graph":[{"@type":"@json","@value":%s}]}]}]`, literal), toJSON(t, want))
				assert.JSONEq(t, toJSON(t, want), toJSON(t, back), "%s, compactArrays %t", container, compactArrays)
			}
		}
	}
}

// Every value that holds literals comes back from the compacted document as it
// was, whatever map or graph the container of the @json term asks for: expansion
// reads a map under such a term as the literal (API §5.1.2 step 13.6).
func TestJSONLiteralUnderATermWithAMap(t *testing.T) {
	literal := func(value string) string { return fmt.Sprintf(`{"@type":"@json","@value":%s}`, value) }
	values := make([]string, 0, 7+2*len(jsonLiterals))
	values = append(values,
		literal(`1`)+`,`+literal(`{"a":2}`),
		`{"@type":"@json","@value":{"a":1},"@index":"k"}`,
		`{"@list":[]}`,
		`{"@list":[`+literal(`1`)+`],"@index":"k"}`,
		`{"@list":[`+literal(`1`)+`,`+literal(`{"a":2}`)+`]}`,
	)
	for _, value := range append([]string{`1`}, jsonLiterals...) {
		values = append(values, literal(value), `{"@list":[`+literal(value)+`]}`)
	}
	for _, container := range []string{
		`"@id"`, `"@index"`, `"@language"`, `"@graph"`, `"@graph","@id"`, `"@graph","@index"`,
		`"@id","@set"`, `"@index","@set"`, `"@language","@set"`, `"@graph","@set"`,
		`"@graph","@id","@set"`, `"@graph","@index","@set"`,
	} {
		context := fromJSON(t, fmt.Sprintf(
			`{"@context":{"@version":1.1,"j":{"@id":"http://e/j","@type":"@json","@container":[%s]}}}`, container))
		for _, value := range values {
			t.Run(container+"/"+value, func(t *testing.T) {
				want := fmt.Sprintf(`[{"@id":"http://e/s","http://e/j":[%s]}]`, value)
				for _, compactArrays := range []bool{true, false} {
					opts := NewJsonLdOptions("")
					opts.CompactArrays = compactArrays
					compacted, err := NewJsonLdProcessor().Compact(fromJSON(t, want), context, opts)
					require.NoError(t, err)
					again, err := NewJsonLdProcessor().Expand(fromJSON(t, toJSON(t, compacted)), nil)
					require.NoError(t, err)
					assert.JSONEq(t, want, toJSON(t, again), "compactArrays %t", compactArrays)
				}
			})
		}
	}
}

// A literal in the default of a frame is compacted as one in the data is.
func TestJSONLiteralInAFrameDefault(t *testing.T) {
	for name, tc := range map[string]struct{ container, literal, want string }{
		"array":            {``, `["a"]`, `["a"]`},
		"array of null":    {``, `[null]`, `[null]`},
		"set, array":       {`,"@container":"@set"`, `["a"]`, `["a"]`},
		"set, two values":  {`,"@container":"@set"`, `["a","b"]`, `["a","b"]`},
		"set, empty array": {`,"@container":"@set"`, `[]`, `[]`},
		"set, map":         {`,"@container":"@set"`, `{"@type":"x"}`, `[{"@type":"x"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			frame := fmt.Sprintf(`{"@context":{"@version":1.1,"j":{"@id":"http://e/j","@type":"@json"%s}},
				"@id":"http://e/s","http://e/j":{"@default":{"@type":"@json","@value":%s}}}`, tc.container, tc.literal)
			opts := NewJsonLdOptions("")
			opts.OmitGraph = true
			out, err := NewJsonLdProcessor().Frame(fromJSON(t, `{"@id":"http://e/s","http://e/p":1}`), fromJSON(t, frame), opts)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, toJSON(t, out["j"]))
		})
	}
}

// §6.1.2 step 12.8.9 takes the key of a property-valued index from the
// property, whose value a term of type @json makes a literal.
func TestJSONLiteralAsAnIndexKey(t *testing.T) {
	doc := fromJSON(t, `{"@context":{"@version":1.1,"v":"http://e/v","i":{"@id":"http://e/i","@type":"@json"},
		"p":{"@id":"http://e/p","@container":"@index","@index":"i"}},"@id":"http://e/s",
		"p":{"x":{"@id":"http://e/a","v":"1"},"y":{"@id":"http://e/b","v":"2","i":["a"]},
		"":{"@id":"http://e/c"},"@none":[{"@id":"http://e/d","i":"@none"},{"@id":"http://e/f","i":{"x":1}}]}}`)
	// Node d's index value "@none" reads as @none, so compaction drops it
	// (§6.1.2: the first value of the container key becomes the map key and that
	// entry is removed; no alias exception). The round trip is lossy there, the
	// standard's own; every other node is unchanged.
	want := fromJSON(t, `{"@context":{"@version":1.1,"v":"http://e/v","i":{"@id":"http://e/i","@type":"@json"},
		"p":{"@id":"http://e/p","@container":"@index","@index":"i"}},"@id":"http://e/s",
		"p":{"x":{"@id":"http://e/a","v":"1"},"y":{"@id":"http://e/b","v":"2","i":["a"]},
		"":{"@id":"http://e/c"},"@none":[{"@id":"http://e/d"},{"@id":"http://e/f","i":{"x":1}}]}}`)
	out, err := NewJsonLdProcessor().Compact(doc, doc.(map[string]interface{})["@context"], nil)
	require.NoError(t, err)
	assert.Equal(t, toJSON(t, want), toJSON(t, out))
}

// A caller may change the output and still use the input.
func TestCompactedJSONLiteralIsACopy(t *testing.T) {
	const literal = `{"a":{"b":[1]},"c":[{"d":1}]}`
	change := func(v interface{}) {
		value := v.(map[string]interface{})
		value["new"] = true
		value["a"].(map[string]interface{})["b"].([]interface{})[0] = "new"
		value["c"].([]interface{})[0].(map[string]interface{})["d"] = "new"
	}
	proc := NewJsonLdProcessor()
	opts := NewJsonLdOptions("")
	opts.OmitGraph = true
	for name, context := range map[string]string{
		"typed term": `{"j":{"@id":"http://e/j","@type":"@json"}}`, "untyped term": `{"j":"http://e/j"}`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := fromJSON(t, context)
			in := fromJSON(t, fmt.Sprintf(`{"@id":"http://e/s","http://e/j":[{"@type":"@json","@value":%s},
				{"@type":"@json","@value":{"a":{"b":[2]},"c":[{"d":2}]}}]}`, literal))
			before := toJSON(t, in)
			compacted, err := proc.Compact(in, ctx, nil)
			require.NoError(t, err)
			framed, err := proc.Frame(in, map[string]interface{}{"@context": ctx}, opts)
			require.NoError(t, err)
			flattened, err := proc.Flatten(in, ctx, nil)
			require.NoError(t, err)
			node := flattened.(map[string]interface{})
			if graph, wrapped := node["@graph"].([]interface{}); wrapped {
				node = graph[0].(map[string]interface{})
			}
			for _, out := range []map[string]interface{}{compacted, framed, node} {
				values := out["j"].([]interface{})
				require.Len(t, values, 2)
				for _, value := range values {
					if name == "untyped term" {
						value = value.(map[string]interface{})["@value"]
					}
					change(value)
				}
			}
			assert.Equal(t, before, toJSON(t, in))
		})
	}

	ctx, err := NewContext(nil, nil).Parse(fromJSON(t, `{"j":{"@id":"http://e/j","@type":"@json"}}`))
	require.NoError(t, err)
	value := fromJSON(t, fmt.Sprintf(`{"@type":"@json","@value":%s}`, literal)).(map[string]interface{})
	got, err := ctx.CompactValue("j", value)
	require.NoError(t, err)
	change(got)
	got, err = NewJsonLdApi().Compact(ctx, "j", value, true)
	require.NoError(t, err)
	change(got)
	assert.JSONEq(t, literal, toJSON(t, value["@value"]))
}

// The exported steps give the literal's own value, and leave the input alone.
func TestJSONLiteralFromExportedSteps(t *testing.T) {
	ctx, err := NewContext(nil, nil).Parse(fromJSON(t, `{"type":"@type","j":{"@id":"http://e/j","@type":"@json"}}`))
	require.NoError(t, err)
	for _, literal := range jsonLiterals {
		value := fromJSON(t, fmt.Sprintf(`{"@type":"@json","@value":%s}`, literal)).(map[string]interface{})

		got, err := ctx.CompactValue("j", value)
		require.NoError(t, err)
		assert.JSONEq(t, literal, toJSON(t, got))

		got, err = NewJsonLdApi().Compact(ctx, "j", value, true)
		require.NoError(t, err)
		assert.JSONEq(t, literal, toJSON(t, got))

		got, err = NewJsonLdApi().Compact(ctx, "", map[string]interface{}{"http://e/j": []interface{}{value}}, true)
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf(`{"j":%s}`, literal), toJSON(t, got))

		assert.JSONEq(t, fmt.Sprintf(`{"@type":"@json","@value":%s}`, literal), toJSON(t, value))
	}
}
