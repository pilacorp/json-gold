package ld

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The values of one language map entry, and of one term with a language, are
// normalized to one lower-case tag that they share. JSON-LD 1.1 §8 lets a
// processor normalize tags to lower case.
func TestExpandedValuesShareTheirLanguageTag(t *testing.T) {
	docs := map[string]string{
		"language map": `{"@context":{"t":{"@id":"urn:t","@container":"@language"}},
			"t":{"EN-GB":["a","b","c"]}}`,
		"scoped context": `{"@context":{"@version":1.1,"v":"urn:v",
			"t":{"@id":"urn:t","@context":{"@language":"EN-GB"}}},
			"t":[{"v":"a"},{"v":"b"},{"v":"c"}]}`,
		"scoped term": `{"@context":{"@version":1.1,
			"t":{"@id":"urn:t","@context":{"v":{"@id":"urn:v","@language":"EN-GB"}}}},
			"t":[{"v":"a"},{"v":"b"},{"v":"c"}]}`,
	}
	for name, doc := range docs {
		t.Run(name, func(t *testing.T) {
			out, err := NewJsonLdProcessor().Expand(fromJSON(t, doc), nil)
			require.NoError(t, err)

			tags := make(map[stringID]bool)
			var values []interface{}
			for _, item := range out[0].(map[string]interface{})["urn:t"].([]interface{}) {
				value := item.(map[string]interface{})
				if inner, isNode := value["urn:v"]; isNode {
					value = inner.([]interface{})[0].(map[string]interface{})
				}
				values = append(values, value["@value"])
				assert.Equal(t, "en-gb", value["@language"])
				tags[identify(value["@language"].(string))] = true
			}
			assert.Equal(t, []interface{}{"a", "b", "c"}, values)
			assert.Len(t, tags, 1, "copies of the tag")
		})
	}
}
