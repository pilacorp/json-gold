package ld

import (
	"fmt"
	"strings"
	"unsafe"
)

// stringID identifies a string by where its bytes are, so using it as a map
// key costs the same for a string of any length. Equal strings stored apart
// have different IDs. The pointer keeps the bytes alive, so an ID in a map is
// never reused for another string.
type stringID struct {
	data   *byte
	length int
}

func identify(s string) stringID {
	return stringID{data: unsafe.StringData(s), length: len(s)}
}

// sharedStrings keeps what one processor call derives from the strings that
// many values share, a language tag, a datatype or an IRI, so that the work on
// the string is done once. A nil *sharedStrings, as on a
// Context the caller builds, keeps nothing.
type sharedStrings struct {
	lowered    map[stringID]string
	joined     map[tagDirection]string
	directions map[stringID]string
	iris       map[string]bool // by content: expansion can build an IRI anew for each value
	concats    map[iriParts]string
	resolved   map[iriParts]string
}

// iriParts are the strings an IRI or a compact IRI is made from: the one that
// many share, such as a namespace, by place and the rest by content.
type iriParts struct {
	shared          stringID
	separator, rest string
}

type tagDirection struct {
	tag       stringID
	direction string
}

func newSharedStrings() *sharedStrings {
	return &sharedStrings{
		lowered:    make(map[stringID]string),
		joined:     make(map[tagDirection]string),
		directions: make(map[stringID]string),
		iris:       make(map[string]bool),
		concats:    make(map[iriParts]string),
		resolved:   make(map[iriParts]string),
	}
}

// lower returns a language tag in lower case, the form JSON-LD 1.1 §8 lets a
// processor normalize language tags to.
func (s *sharedStrings) lower(tag string) string {
	if s == nil {
		return strings.ToLower(tag)
	}
	id := identify(tag)
	lowered, found := s.lowered[id]
	if !found {
		lowered = strings.ToLower(tag)
		s.lowered[id] = lowered
	}
	return lowered
}

// withDirection returns the key that the inverse context (JSON-LD 1.1 API
// §4.3.2) has for a language tag together with a base direction. Only two
// strings are kept; an entry of any other type is written anew each time.
func (s *sharedStrings) withDirection(language, direction interface{}) string {
	tag, isTag := language.(string)
	dir, isDir := direction.(string)
	if s == nil || !isTag || !isDir {
		return fmt.Sprintf("%s_%s", language, direction)
	}
	id := tagDirection{tag: identify(tag), direction: dir}
	joined, found := s.joined[id]
	if !found {
		joined = tag + "_" + dir
		s.joined[id] = joined
	}
	return joined
}

// directionOf returns the part of a preferred value of term selection
// (JSON-LD 1.1 API §6.2.2) from its last underscore on, or "" if it has none.
// The value is a language tag, with or without a direction, a datatype or a
// keyword.
func (s *sharedStrings) directionOf(preferred string) string {
	if s != nil {
		if direction, found := s.directions[identify(preferred)]; found {
			return direction
		}
	}
	direction := ""
	if at := strings.LastIndexByte(preferred, '_'); at >= 0 {
		direction = preferred[at:]
	}
	if s != nil {
		s.directions[identify(preferred)] = direction
	}
	return direction
}

// wellFormedIRI is the function of that name, for the datatype of a value.
func (s *sharedStrings) wellFormedIRI(datatype string) bool {
	if s == nil {
		return wellFormedIRI(datatype)
	}
	ok, found := s.iris[datatype]
	if !found {
		ok = wellFormedIRI(datatype)
		s.iris[datatype] = ok
	}
	return ok
}

// concat returns prefix + separator + rest.
func (s *sharedStrings) concat(prefix, separator, rest string) string {
	if s == nil {
		return prefix + separator + rest
	}
	parts := iriParts{shared: identify(prefix), separator: separator, rest: rest}
	whole, found := s.concats[parts]
	if !found {
		whole = prefix + separator + rest
		s.concats[parts] = whole
	}
	return whole
}

// resolve is the function Resolve.
func (s *sharedStrings) resolve(base, reference string) string {
	if s == nil {
		return Resolve(base, reference)
	}
	parts := iriParts{shared: identify(base), rest: reference}
	iri, found := s.resolved[parts]
	if !found {
		iri = Resolve(base, reference)
		s.resolved[parts] = iri
	}
	return iri
}
