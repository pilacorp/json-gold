// Copyright 2015-2017 Piprate Limited
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package ld

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pilacorp/json-gold/ld/internal/jsoncanonicalizer"
)

// Node is the value of a subject, predicate or object
// i.e. a IRI reference, blank node or literal.
type Node interface {
	// GetValue returns the node's value.
	GetValue() string

	// Equal returns true if this node is equal to the given node.
	Equal(n Node) bool
}

// Literal represents a literal value.
type Literal struct {
	Value    string
	Datatype string
	Language string
}

// NewLiteral creates a new instance of Literal.
func NewLiteral(value string, datatype string, language string) Literal {
	l := Literal{
		Value:    value,
		Language: language,
	}

	if datatype != "" {
		l.Datatype = datatype
	} else {
		l.Datatype = XSDString
	}

	return l
}

// GetValue returns the node's value.
func (l Literal) GetValue() string {
	return l.Value
}

// Equal returns true if this node is equal to the given node.
func (l Literal) Equal(n Node) bool {
	ol, ok := n.(*Literal)
	if !ok {
		return false
	}

	if l.Value != ol.Value {
		return false
	}

	if l.Language != ol.Language {
		return false
	}

	if l.Datatype != ol.Datatype {
		return false
	}

	return true
}

// IRI represents an IRI value.
type IRI struct {
	Value string
}

// NewIRI creates a new instance of IRI.
func NewIRI(iri string) IRI {
	i := IRI{
		Value: iri,
	}

	return i
}

// GetValue returns the node's value.
func (iri IRI) GetValue() string {
	return iri.Value
}

// Equal returns true if this node is equal to the given node.
func (iri IRI) Equal(n Node) bool {
	if oiri, ok := n.(*IRI); ok {
		return iri.Value == oiri.Value
	}

	return false
}

// BlankNode represents a blank node value.
type BlankNode struct {
	Attribute string
}

// NewBlankNode creates a new instance of BlankNode.
func NewBlankNode(attribute string) BlankNode {
	bn := BlankNode{
		Attribute: attribute,
	}

	return bn
}

// GetValue returns the node's value.
func (bn BlankNode) GetValue() string {
	return bn.Attribute
}

// Equal returns true if this node is equal to the given node.
func (bn BlankNode) Equal(n Node) bool {
	if obn, ok := n.(*BlankNode); ok {
		return bn.Attribute == obn.Attribute
	}

	return false
}

// IsBlankNode returns true if the given node is a blank node
func IsBlankNode(node Node) bool {
	_, isBlankNode := node.(BlankNode)
	return isBlankNode
}

// IsIRI returns true if the given node is an IRI node
func IsIRI(node Node) bool {
	_, isIRI := node.(IRI)
	return isIRI
}

// IsLiteral returns true if the given node is a literal node
func IsLiteral(node Node) bool {
	_, isLiteral := node.(Literal)
	return isLiteral
}

var patternInteger = regexp.MustCompile(`^[\-+]?\d+$`)
var patternDouble = regexp.MustCompile(`^(\+|-)?(\d+(\.\d*)?|\.\d+)([Ee](\+|-)?\d+)?$`)

// RdfToObject converts an RDF triple object to a JSON-LD object, with the
// rules of JSON-LD 1.1 processing mode.
func RdfToObject(n Node, useNativeTypes bool) (map[string]interface{}, error) {
	return rdfToObject(n, useNativeTypes, true)
}

// rdfToObject is §8.4.2 RDF to Object Conversion. jsonLiterals is false in
// json-ld-1.0 processing mode, where rdf:JSON is an ordinary datatype.
func rdfToObject(n Node, useNativeTypes bool, jsonLiterals bool) (map[string]interface{}, error) {
	// If value is an an IRI or a blank node identifier, return a new
	// JSON object consisting
	// of a single member @id whose value is set to value.
	if IsIRI(n) || IsBlankNode(n) {
		return map[string]interface{}{
			"@id": n.GetValue(),
		}, nil
	}

	literal := n.(Literal)

	// §8.4.2: a JSON literal becomes its JSON value with @type @json.
	if jsonLiterals && literal.Datatype == RDFJSONLiteral {
		var v interface{}
		if !utf8.ValidString(literal.Value) {
			return nil, NewJsonLdError(InvalidJsonLiteral, "JSON literal is not valid UTF-8")
		}
		if err := json.Unmarshal([]byte(literal.Value), &v); err != nil {
			return nil, NewJsonLdError(InvalidJsonLiteral, err)
		}
		return map[string]interface{}{"@value": v, "@type": "@json"}, nil
	}

	// convert literal object to JSON-LD
	rval := map[string]interface{}{
		"@value": literal.GetValue(),
	}

	// add language
	if literal.Language != "" {
		rval["@language"] = literal.Language
	} else {
		// add datatype
		datatype := literal.Datatype
		value := literal.Value
		if useNativeTypes {
			// use native datatypes for certain xsd types
			switch datatype {
			case XSDString:
				// prevent default case from matching, i.e. prevent adding @type for xsd:string
			case XSDBoolean:
				// "1" and "0" are in the xsd:boolean lexical space too
				// (XML Schema 1.1 Part 2 §3.3.2; test fromRdf #t0027).
				switch value {
				case "true", "1":
					rval["@value"] = true
				case "false", "0":
					rval["@value"] = false
				default:
					// do not replace the value but add the boolean type
					rval["@type"] = datatype
				}
			// §8.4.2: a value with no native JSON form, such as an integer
			// outside int64, "INF" or a double that overflows, stays a typed
			// string (test fromRdf #t0027).
			case XSDInteger: // http://www.w3.org/TR/xmlschema11-2/#integer
				if i, err := strconv.ParseInt(value, 10, 64); err == nil && patternInteger.MatchString(value) {
					rval["@value"] = i
				} else {
					rval["@type"] = datatype
				}
			case XSDDouble, XSDFloat: // http://www.w3.org/TR/xmlschema11-2/#nt-doubleRep
				// ParseFloat accepts "NaN" and "Inf", and reports overflow as an error.
				if d, err := strconv.ParseFloat(value, 64); err == nil && patternDouble.MatchString(value) &&
					!math.IsNaN(d) && !math.IsInf(d, 0) {
					rval["@value"] = d
				} else {
					rval["@type"] = datatype
				}
			default:
				// do not add xsd:string type
				rval["@type"] = datatype
			}
		} else if datatype != XSDString {
			rval["@type"] = datatype
		}
	}

	return rval, nil
}

// objectToRDF converts a JSON-LD value object to an RDF literal or a JSON-LD string or
// node object to an RDF resource.
func objectToRDF(item interface{}, issuer *IdentifierIssuer, graphName string, triples []*Quad, safeMode bool) (Node, []*Quad, error) {
	// convert value object to RDF
	if IsValue(item) {
		itemMap := item.(map[string]interface{})
		value := itemMap["@value"]
		datatype := itemMap["@type"]

		// JSON-LD 1.1 API §8.2.2 handles @json before the boolean and
		// number steps, so a JSON number keeps its JCS form (1.23, not 1.23E0).
		if datatype == "@json" {
			// jsoncanonicalizer.Transform takes only an object or
			// an array, so a primitive is canonicalized inside a
			// one-item array and the brackets are dropped. Its
			// encoding/json form is not JCS: it escapes <, > and &.
			_, isMap := value.(map[string]interface{})
			_, isArr := value.([]interface{})
			wrap := !isMap && !isArr
			toCanon := value
			if wrap {
				toCanon = []interface{}{value}
			}
			marshaled, err := json.Marshal(toCanon)
			if err != nil {
				return nil, triples, NewJsonLdError(InvalidJsonLiteral, err)
			}
			jsonLiteralValByte, err := jsoncanonicalizer.Transform(marshaled)
			if err != nil {
				return nil, triples, NewJsonLdError(InvalidJsonLiteral, err)
			}
			if wrap {
				jsonLiteralValByte = jsonLiteralValByte[1 : len(jsonLiteralValByte)-1]
			}

			return NewLiteral(string(jsonLiteralValByte), RDFJSONLiteral, ""), triples, nil
		}

		// §8.2.2: a datatype that is no IRI gives null, and so no statement.
		// Expansion gives a value under a @type container an array of types.
		datatypeStr, isString := datatype.(string)
		if datatype != nil && !isString {
			if safeMode {
				return nil, triples, NewJsonLdError(InvalidRdfTerm,
					fmt.Sprintf("the @type of a value object is not an IRI: %v", datatype))
			}
			return nil, triples, nil
		}

		// convert to XSD datatypes as appropriate
		booleanVal, isBool := value.(bool)
		floatVal, isFloat := value.(float64)

		if !isBool && !isFloat {
			// if document was created using a standard JSON decoder from json package
			// we need to be careful with float and integer representations.
			// If the client code sets UseNumber() property of json.Decoder
			// (see https://golang.org/pkg/encoding/json/#Decoder.UseNumber )
			// the logic above for discovering floats and integers will fail
			// because they would be represented as json.Number and not float64.
			// The code below takes care of it so it doesn't matter
			// how the document was decoded from JSON.
			if number, isNumber := value.(json.Number); isNumber {
				var floatErr error
				floatVal, floatErr = number.Float64()
				if floatErr != nil {
					// Out of float64 range: no xsd:double or xsd:integer can hold it.
					return nil, triples, NewJsonLdError(InvalidValueObjectValue,
						fmt.Errorf("number %s: %w", number, floatErr))
				}
				isFloat = true
			}
		}

		// JSON-LD 1.1 API §8.2.2 steps 10 and 11: a number with no
		// fractional part and an absolute value below 10^21 is an
		// xsd:integer. int64(floatVal) is not used: a float64 at or above
		// 2^63 converts to a different int64 on each CPU architecture.
		isInteger := isFloat && math.Trunc(floatVal) == floatVal && math.Abs(floatVal) < 1e21

		if isBool || isFloat {
			// convert to XSD datatype
			if isBool {
				if datatype == nil {
					return NewLiteral(strconv.FormatBool(booleanVal), XSDBoolean, ""), triples, nil
				} else {
					return NewLiteral(strconv.FormatBool(booleanVal), datatypeStr, ""), triples, nil
				}
			} else if (isFloat && !isInteger) || XSDDouble == datatypeStr {
				canonicalDouble := GetCanonicalDouble(floatVal)
				if datatype == nil {
					return NewLiteral(canonicalDouble, XSDDouble, ""), triples, nil
				} else {
					return NewLiteral(canonicalDouble, datatypeStr, ""), triples, nil
				}
			} else {
				if datatype == nil {
					return NewLiteral(canonicalInteger(floatVal), XSDInteger, ""), triples, nil
				} else {
					return NewLiteral(canonicalInteger(floatVal), datatype.(string), ""), triples, nil
				}
			}
		} else if langVal, hasLang := itemMap["@language"]; hasLang {
			if datatype == nil {
				return NewLiteral(value.(string), RDFLangString, langVal.(string)), triples, nil
			} else {
				return NewLiteral(value.(string), datatype.(string), langVal.(string)), triples, nil
			}
		} else {
			if datatype == nil {
				return NewLiteral(value.(string), XSDString, ""), triples, nil
			} else {
				return NewLiteral(value.(string), datatype.(string), ""), triples, nil
			}
		}
	} else if IsList(item) {
		// if item is a list object, initialize list_results as an empty array,
		// and object to the result of the List Conversion algorithm, passing
		// the value associated with the @list key from item and list_results.
		return parseList(item.(map[string]interface{})["@list"].([]interface{}), issuer, graphName, triples, safeMode)
	} else {
		// convert string/node object to RDF
		var id string
		if itemMap, isMap := item.(map[string]interface{}); isMap {
			id = itemMap["@id"].(string)
			if IsRelativeIri(id) {
				if safeMode {
					return nil, triples, relativeIRIError("object", id)
				}
				return nil, triples, nil
			}
		} else {
			id = item.(string)
		}
		if strings.Index(id, "_:") == 0 {
			// NOTE: once again no need to rename existing blank nodes
			return NewBlankNode(id), triples, nil
		} else {
			return NewIRI(id), triples, nil
		}
	}
}

func parseList(list []interface{}, issuer *IdentifierIssuer, graphName string, triples []*Quad, safeMode bool) (Node, []*Quad, error) {

	var res Node
	var last interface{}

	// is result is the head of the list?
	if len(list) > 0 {
		last = list[len(list)-1]
		res = NewBlankNode(issuer.GetId(""))
	} else {
		res = nilIRI
	}
	subj := res

	var obj Node
	var err error
	for i := 0; i < len(list)-1; i++ {
		obj, triples, err = objectToRDF(list[i], issuer, graphName, triples, safeMode)
		if err != nil {
			return nil, triples, err
		}
		next := NewBlankNode(issuer.GetId(""))
		// §8.3.2: a null object, such as a relative IRI, gets no
		// rdf:first triple; the list still links on through rdf:rest.
		if obj != nil {
			triples = append(triples, NewQuad(subj, first, obj, graphName))
		}
		triples = append(triples, NewQuad(subj, rest, next, graphName))
		subj = next
	}

	// tail of list
	if last != nil {
		obj, triples, err = objectToRDF(last, issuer, graphName, triples, safeMode)
		if err != nil {
			return nil, triples, err
		}
		if obj != nil {
			triples = append(triples, NewQuad(subj, first, obj, graphName))
		}
		triples = append(triples, NewQuad(subj, rest, nilIRI, graphName))
	}

	return res, triples, nil
}

// canonicalInteger writes an integral float64 below 10^21 in the canonical
// lexical form of JSON-LD 1.1 API §8.6: decimal digits with an optional
// leading minus sign, so no exponent and no "-0".
func canonicalInteger(f float64) string {
	if f == 0 {
		return "0"
	}
	return strconv.FormatFloat(f, 'f', 0, 64)
}
