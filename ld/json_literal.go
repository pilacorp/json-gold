package ld

// jsonLiteral is the value of a JSON literal inside output that compaction or
// framing is still building. JSON-LD 1.1 §4.2.2 has a processor treat the
// value as a JSON literal "rather than interpreting it further as JSON-LD",
// so to the code that walks the output it is one value: not null, not an
// array and not a map. withoutLiterals puts the value itself in its place at
// the end.
type jsonLiteral struct {
	value interface{}
}

// withoutLiterals replaces every jsonLiteral in compacted output, which it
// changes in place, with a copy of the value it holds: the value itself is the
// caller's input.
func withoutLiterals(output interface{}) interface{} {
	switch v := output.(type) {
	case jsonLiteral:
		return CloneDocument(v.value)
	case []interface{}:
		for i, item := range v {
			if literal, isLiteral := item.(jsonLiteral); isLiteral {
				v[i] = CloneDocument(literal.value)
			} else {
				withoutLiterals(item)
			}
		}
	case map[string]interface{}:
		for key, entry := range v {
			if literal, isLiteral := entry.(jsonLiteral); isLiteral {
				v[key] = CloneDocument(literal.value)
			} else {
				withoutLiterals(entry)
			}
		}
	}
	return output
}

// addCompacted adds a compacted item to a property of the compacted output,
// always as an array if asArray. A JSON literal whose value is an array is
// one already, so on its own it is not wrapped in another (test compact
// #tjs07). The default of a frame stands in a @preserve entry.
func addCompacted(output map[string]interface{}, property string, item interface{}, asArray bool) {
	value := item
	if preserve, isMap := item.(map[string]interface{}); isMap && len(preserve) == 1 && preserve["@preserve"] != nil {
		value = preserve["@preserve"]
	}
	if literal, isLiteral := value.(jsonLiteral); isLiteral {
		_, isArray := literal.value.([]interface{})
		asArray = asArray && !isArray
	}
	AddValue(output, property, item, asArray, false, true, false)
}
